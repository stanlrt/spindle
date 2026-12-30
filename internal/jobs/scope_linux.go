//go:build linux

package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Roots of the process and cgroup file systems. Tests point them at fake
// trees; production code never reassigns them.
var (
	procRoot   = "/proc"
	cgroupRoot = "/sys/fs/cgroup"
)

const (
	// scopeProbeWait bounds the probe of the user manager.
	scopeProbeWait = 5 * time.Second
	// scopeCtlWait bounds one systemctl call.
	scopeCtlWait = 5 * time.Second
)

// scopeUnit names the systemd scope of job id: the first 8 hex digits of
// sha256 of the run token keep jobs of two runs apart, and job ids are valid
// unit characters.
func scopeUnit(run, id string) string {
	sum := sha256.Sum256([]byte(run))
	return "spindle-" + hex.EncodeToString(sum[:])[:8] + "-" + id
}

// scopeArgv is the systemd-run argument list that runs abs with args in the
// scope unit, capped at memKB when it is above zero. No shell is involved.
func scopeArgv(unit string, memKB int64, abs string, args []string) []string {
	out := []string{"--user", "--scope", "--quiet", "--unit", unit}
	if memKB > 0 {
		out = append(out, "-p", "MemoryMax="+strconv.FormatInt(memKB, 10)+"K")
	}
	out = append(out, "-p", "MemorySwapMax=0", "-p", "OOMPolicy=stop", "--", abs)
	return append(out, args...)
}

// buildChild returns the command that runs job's argv and the scope unit it
// runs in. Mode "auto" or "on" runs it in a systemd user scope when the user
// manager answers a probe (ctx ends the probe at once); otherwise, and for a command that cannot be found
// (it then fails to start, exit 127), the command runs plain and the unit is
// empty. A fallback is logged to log.
func buildChild(ctx context.Context, job Job, mode string, memKB int64, log io.Writer) (*exec.Cmd, string) {
	plain := exec.Command(job.Argv[0], job.Argv[1:]...)
	plain.Dir = job.Dir
	if mode != "auto" && mode != "on" {
		return plain, ""
	}
	abs, err := resolveArgv0(job.Argv[0], job.Dir)
	if err != nil {
		return plain, ""
	}
	unit := scopeUnit(job.Run, job.ID)
	if err := probeScope(ctx, unit); err != nil {
		if ctx.Err() != nil {
			return plain, "" // stopped during the probe: nothing to report
		}
		if mode == "on" {
			fmt.Fprintf(log, "spindle: warning: systemd scope unavailable, running without it: %v\n", err)
		} else {
			fmt.Fprintf(log, "spindle: systemd scope unavailable, running without it: %v\n", err)
		}
		return plain, ""
	}
	cmd := exec.Command("systemd-run", scopeArgv(unit, memKB, abs, job.Argv[1:])...)
	cmd.Dir = job.Dir
	return cmd, unit
}

// resolveArgv0 returns the absolute path of the command, a name with a slash
// being relative to dir.
func resolveArgv0(argv0, dir string) (string, error) {
	if strings.ContainsRune(argv0, '/') {
		if !filepath.IsAbs(argv0) {
			argv0 = filepath.Join(dir, argv0)
		}
	}
	path, err := exec.LookPath(argv0)
	if err != nil {
		return "", err
	}
	return filepath.Abs(path)
}

// probeScope starts a throwaway scope that runs `true`. systemd-run exits 1
// both when it fails and when the command exits 1, so this probe is the only
// failure test.
func probeScope(ctx context.Context, unit string) error {
	ctx, cancel := context.WithTimeout(ctx, scopeProbeWait)
	defer cancel()
	probe := unit + "-probe"
	out, err := exec.CommandContext(ctx, "systemd-run", "--user", "--scope", "--quiet",
		"--unit", probe, "--", "true").CombinedOutput()
	if err != nil {
		// A probe killed mid-start can leave its unit loaded or failed.
		_, _ = scopeCtl("reset-failed", probe+".scope")
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

// cgroupPathOf returns the unified cgroup path (the `0::` line) of pid.
func cgroupPathOf(pid int) (string, bool) {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			return path, true
		}
	}
	return "", false
}

// scopePathOf returns the cgroup path of pid when it is the scope unit's own
// cgroup, "" otherwise (after a fallback the child's cgroup is the harness's
// unit, which must never be touched).
func scopePathOf(pid int, unit string) string {
	if unit == "" || pid <= 1 {
		return ""
	}
	path, ok := cgroupPathOf(pid)
	if !ok || !ownScopePath(path, unit) {
		return ""
	}
	return path
}

// scopePathViaSystemd asks the user manager for the control group of unit's
// scope. It needs no live child, so Stop can find the scope after the child
// is gone. The caller validates the path with ownScopePath.
func scopePathViaSystemd(unit string) string {
	if unit == "" {
		return ""
	}
	out, err := scopeCtl("show", "-p", "ControlGroup", "--value", unit+".scope")
	if err != nil || out == "" || !ownScopePath(out, unit) {
		return ""
	}
	return out
}

// killScope kills the scope of rec that pid belongs to (see killScopePath).
func killScope(jobsDir string, rec Job, pid int) error {
	return killScopePath(jobsDir, rec, scopePathOf(pid, rec.Scope))
}

// killScopePath ends the processes of rec's scope cgroup. path comes from
// scopePathOf and is checked again: only a path that ends in
// /<rec.Scope>.scope is ever touched.
//
// The scope is never killed blindly. Its processes are listed and each is
// checked against the hard guard (the owner, this process and their
// ancestors) and the rule that spares another alive job (a nested job's
// supervisor lives in the outer scope). When a process fails the check, or a
// guarded process sits in the scope or below it, the scope is neither frozen
// (the freezer would stop this process too, and nothing would thaw it) nor
// killed whole: the allowed processes are killed one by one, by pid and start
// token. Otherwise the scope is frozen (so no process can enter or leave),
// listed and checked again, and only then killed whole with cgroup.kill (or
// `systemctl kill` before Linux 5.14), and thawed at the end. Without a
// working freezer the processes are killed one by one.
func killScopePath(jobsDir string, rec Job, path string) error {
	unit := rec.Scope
	if unit == "" || unit != scopeUnit(rec.Run, rec.ID) || path == "" || !ownScopePath(path, unit) {
		return nil
	}
	dir := filepath.Join(cgroupRoot, path)
	if _, err := os.Stat(dir); err != nil {
		return nil // the scope is already gone
	}
	g := newGuard()
	allowed, v, err := scopeVictims(jobsDir, rec, dir, g)
	if errors.Is(err, fs.ErrNotExist) {
		return scopeEnded(unit)
	}
	if err != nil {
		return fmt.Errorf("jobs: kill scope %s: %w", unit, err)
	}
	// A guarded process, or this job's own supervisor, in or below the scope
	// means no freeze: the freezer would stop the stopper too. A process of
	// another alive job only rules out the whole-scope kill; the freeze still
	// holds the scope still, so the per-pid kills below leave no escapee.
	if v.hold || g.inCgroup(path) {
		return killEach(unit, allowed)
	}
	freeze := filepath.Join(dir, "cgroup.freeze")
	if _, err := os.Stat(freeze); err != nil {
		return killEach(unit, allowed) // no freezer: the check cannot be made race-free
	}
	if err := writeCgroupFile(freeze, "1"); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return scopeEnded(unit)
		}
		fmt.Fprintf(guardLog, "spindle: cannot freeze scope %s, killing its processes one by one: %v\n", unit, err)
		return killEach(unit, allowed)
	}
	defer writeCgroupFile(freeze, "0")
	// Frozen: nothing forks or leaves now, so this listing is final.
	allowed, v, err = scopeVictims(jobsDir, rec, dir, g)
	if errors.Is(err, fs.ErrNotExist) {
		return scopeEnded(unit)
	}
	if err != nil {
		return fmt.Errorf("jobs: kill scope %s: %w", unit, err)
	}
	if v.hold || v.foreign {
		return killEach(unit, allowed) // a fatal signal ends a frozen task
	}
	killFile := filepath.Join(dir, "cgroup.kill")
	if _, err := os.Stat(killFile); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, serr := os.Stat(dir); errors.Is(serr, fs.ErrNotExist) {
				return scopeEnded(unit)
			}
		}
		_, err := scopeCtl("kill", "--signal=SIGKILL", unit+".scope")
		return err
	}
	if err := writeCgroupFile(killFile, "1"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("jobs: kill scope %s: %w", unit, err)
	}
	return nil
}

// scopeEnded logs, once, that the scope's cgroup vanished while it was being
// killed (systemd removes it when its last process exits) and returns nil:
// nothing is left to kill.
func scopeEnded(unit string) error {
	fmt.Fprintf(guardLog, "spindle: scope %s ended before it could be killed\n", unit)
	return nil
}

// victimVerdict says why a scope cannot be killed whole: hold is a process
// that must survive and must not be frozen with (this job's own supervisor, or
// one the guard refuses, logged); foreign is a process of another alive job.
type victimVerdict struct{ hold, foreign bool }

// scopeVictims lists the processes of the scope cgroup at dir and of every
// cgroup below it (cgroup.kill and the freezer act on the whole subtree) and
// returns the ones that may be killed.
func scopeVictims(jobsDir string, rec Job, dir string, g guard) (allowed []TagProc, v victimVerdict, err error) {
	procs, err := scopeTreeProcs(dir)
	if err != nil {
		return nil, v, err
	}
	for _, pid := range procs {
		p, ok := readProc(pid, bootTime())
		if !ok {
			continue // gone since the listing
		}
		if pid == rec.SupervisorPID {
			v.hold = true
			continue
		}
		if g.refuses(p.PID, p.Owner) {
			g.log(p.PID)
			v.hold = true
			continue
		}
		if p.Job != "" && p.Job != rec.ID {
			if _, found, alive := jobLive(jobsDir, p.Job); found && alive {
				v.foreign = true
				continue
			}
		}
		allowed = append(allowed, p)
	}
	return allowed, v, nil
}

// scopeTreeProcs lists the pids of every cgroup.procs file at or below dir.
// The top file must be readable; a directory that vanishes meanwhile is skipped.
func scopeTreeProcs(dir string) ([]int, error) {
	top, err := scopeProcs(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	var out []int
	add := func(pids []int) {
		for _, p := range pids {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	add(top)
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || path == dir {
			return nil
		}
		if pids, err := scopeProcs(filepath.Join(path, "cgroup.procs")); err == nil {
			add(pids)
		}
		return nil
	})
	return out, nil
}

// inCgroup reports whether a process the guard protects lives in the cgroup
// at path or below it.
func (g guard) inCgroup(path string) bool {
	for pid := range g.protected {
		if p, ok := cgroupPathOf(pid); ok && (p == path || strings.HasPrefix(p, path+"/")) {
			return true
		}
	}
	return false
}

// killEach sends SIGKILL to each of procs, by pid and start token.
func killEach(unit string, procs []TagProc) error {
	for _, p := range procs {
		if err := sendSignal(p, syscall.SIGKILL); err != nil && !errors.Is(err, errNotSignalled) {
			return fmt.Errorf("jobs: kill scope %s: %w", unit, err)
		}
	}
	return nil
}

// writeCgroupFile writes v to an existing cgroup control file.
func writeCgroupFile(path, v string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(v)
	return errors.Join(werr, f.Close())
}

// scopeProcs lists the pids of a cgroup.procs file.
func scopeProcs(path string) ([]int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, f := range strings.Fields(string(b)) {
		if n, err := strconv.Atoi(f); err == nil && n > 1 {
			out = append(out, n)
		}
	}
	return out, nil
}

// scopeCtl runs `systemctl --user <args>` with a timeout.
func scopeCtl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), scopeCtlWait)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

// scopeStats reads a scope's memory files while the job runs: the scope's
// cgroup is removed when its last process exits, so nothing can be read after
// the exit. It keeps the largest anon + shmem and the last oom_kill count.
// The page cache (the `file` line, memory.peak) is deliberately not counted.
type scopeStats struct {
	pid  int
	unit string
	dir  string
	// peakKB is the largest anon + shmem seen, in KB; oomKill the last
	// memory.events oom_kill count.
	peakKB, oomKill int64
}

func newScopeStats(pid int, unit string) *scopeStats {
	return &scopeStats{pid: pid, unit: unit}
}

// sample reads the scope once. It does nothing until the child has moved into
// its own scope's cgroup, and keeps the last values once the cgroup is gone.
func (s *scopeStats) sample() {
	if s.dir == "" {
		path := scopePathOf(s.pid, s.unit)
		if path == "" {
			return
		}
		s.dir = filepath.Join(cgroupRoot, path)
	}
	if b, err := os.ReadFile(filepath.Join(s.dir, "memory.stat")); err == nil {
		stat := keyedInts(string(b))
		if kb := (stat["anon"] + stat["shmem"]) / 1024; kb > s.peakKB {
			s.peakKB = kb
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.dir, "memory.events")); err == nil {
		if n, ok := keyedInts(string(b))["oom_kill"]; ok {
			s.oomKill = n
		}
	}
}

// keyedInts parses "key value" lines.
func keyedInts(s string) map[string]int64 {
	out := map[string]int64{}
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			out[k] = n
		}
	}
	return out
}

// finishScope runs after the scope's main child exited. It reports whether
// the scope was out-of-memory killed (the unit's Result or a sampled oom_kill
// count), logs it, and resets the unit: a failed scope stays loaded until
// then.
func finishScope(unit string, oomKill, memKB int64, log io.Writer) bool {
	result, _ := scopeCtl("show", "-p", "Result", "--value", unit+".scope")
	oom := result == "oom-kill" || oomKill > 0
	if oom {
		fmt.Fprintf(log, "spindle: oom-killed at %d KB\n", memKB)
	}
	_, _ = scopeCtl("reset-failed", unit+".scope")
	return oom
}
