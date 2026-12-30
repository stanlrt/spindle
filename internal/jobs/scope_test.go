//go:build linux

package jobs

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Scope-stopper mode: from inside a scope, kill that scope like a job that
// stops its own step, write the result and exit.
func init() {
	scopeStopperMain = func() {
		unit := os.Getenv("SPINDLE_TEST_KILL_SCOPE")
		path, _ := cgroupPathOf(os.Getpid())
		res := "ok " + path
		rec := Job{ID: os.Getenv("SPINDLE_TEST_KILL_SCOPE_ID"), Run: os.Getenv("SPINDLE_TEST_KILL_SCOPE_RUN"), Scope: unit}
		if err := killScopePath(os.Getenv("SPINDLE_TEST_KILL_SCOPE_DIR"), rec, path); err != nil {
			res = "error " + err.Error()
		}
		os.WriteFile(os.Getenv("SPINDLE_TEST_KILL_SCOPE_OUT"), []byte(res+"\n"), 0o644)
		os.Exit(0)
	}
}

// fakeBin puts an executable shell script named name first on PATH.
func fakeBin(t *testing.T, name, script string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// withAdmit installs an Admit that sets the scope fields, for one test.
func withAdmit(t *testing.T, memKB int64, mode string) {
	t.Helper()
	old := Admit
	Admit = func(ctx context.Context, j *Job) error {
		j.MemoryMaxKB = memKB
		j.ScopeMode = mode
		return nil
	}
	t.Cleanup(func() { Admit = old })
}

func TestScopeUnitName(t *testing.T) {
	u := scopeUnit("run-r1-abc", "j1abc")
	if !strings.HasPrefix(u, "spindle-") || !strings.HasSuffix(u, "-j1abc") {
		t.Fatalf("unit = %q", u)
	}
	if len(u) != len("spindle-")+8+len("-j1abc") {
		t.Errorf("unit = %q, want 8 hex digits between the prefix and the job id", u)
	}
	if scopeUnit("run-r1-abc", "j1abc") != u || scopeUnit("run-r2-abc", "j1abc") == u {
		t.Error("unit must be stable per run token and differ across run tokens")
	}
}

func TestScopeArgv(t *testing.T) {
	got := scopeArgv("spindle-aa-j1", 51200, "/usr/bin/sleep", []string{"5", "a b"})
	want := []string{"--user", "--scope", "--quiet", "--unit", "spindle-aa-j1",
		"-p", "MemoryMax=51200K", "-p", "MemorySwapMax=0", "-p", "OOMPolicy=stop",
		"--", "/usr/bin/sleep", "5", "a b"}
	if !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
	got = scopeArgv("spindle-aa-j1", 0, "/usr/bin/true", nil)
	if slices.Contains(got, "-p") && strings.Contains(strings.Join(got, " "), "MemoryMax=") {
		t.Errorf("MemoryMax present at 0: %q", got)
	}
	if !strings.Contains(strings.Join(got, " "), "MemorySwapMax=0") || !strings.Contains(strings.Join(got, " "), "OOMPolicy=stop") {
		t.Errorf("missing fixed properties: %q", got)
	}
}

func TestBuildChildScopeCommand(t *testing.T) {
	fakeBin(t, "systemd-run", "exit 0") // probe succeeds
	j := Job{ID: "j1x", Run: "run-a", Argv: []string{"sleep", "1"}, Dir: t.TempDir()}
	cmd, unit := buildChild(t.Context(), j, "on", 2048, os.Stderr)
	if unit != scopeUnit("run-a", "j1x") {
		t.Fatalf("unit = %q", unit)
	}
	if filepath.Base(cmd.Path) != "systemd-run" || !filepath.IsAbs(cmd.Path) {
		t.Errorf("path = %q", cmd.Path)
	}
	sleep, _ := exec.LookPath("sleep")
	if !slices.Contains(cmd.Args, sleep) || !slices.Contains(cmd.Args, "MemoryMax=2048K") {
		t.Errorf("args = %q, want absolute sleep %q and MemoryMax=2048K", cmd.Args, sleep)
	}
	if cmd.Dir != j.Dir {
		t.Errorf("Dir = %q", cmd.Dir)
	}
}

func TestBuildChildOffAndMissing(t *testing.T) {
	j := Job{ID: "j1x", Run: "r", Argv: []string{"sleep", "1"}}
	for _, mode := range []string{"", "off", "bogus"} {
		cmd, unit := buildChild(t.Context(), j, mode, 100, os.Stderr)
		if unit != "" || cmd.Args[0] != "sleep" {
			t.Errorf("mode %q: unit %q args %q, want a plain child", mode, unit, cmd.Args)
		}
	}
	missing := Job{ID: "j1x", Run: "r", Argv: []string{"no-such-command-spindle"}}
	cmd, unit := buildChild(t.Context(), missing, "on", 100, os.Stderr)
	if unit != "" || cmd.Args[0] != "no-such-command-spindle" {
		t.Errorf("missing command: unit %q args %q, want a plain child that fails to start", unit, cmd.Args)
	}
}

func TestFailedProbeFallsBack(t *testing.T) {
	fakeBin(t, "systemd-run", "exit 1")
	for _, mode := range []string{"auto", "on"} {
		var log strings.Builder
		cmd, unit := buildChild(t.Context(), Job{ID: "j1x", Run: "r", Argv: []string{"sleep", "1"}}, mode, 100, &log)
		if unit != "" || cmd.Args[0] != "sleep" {
			t.Errorf("%s: unit %q args %q, want the plain child", mode, unit, cmd.Args)
		}
		if !strings.Contains(log.String(), "systemd scope unavailable") {
			t.Errorf("%s: log = %q, want the fallback line", mode, log.String())
		}
		if (mode == "on") != strings.Contains(log.String(), "warning") {
			t.Errorf("%s: log = %q, want a warning only for on", mode, log.String())
		}
	}
}

func TestFailedProbeJobStillRuns(t *testing.T) {
	fakeBin(t, "systemd-run", "exit 1")
	withAdmit(t, 100, "auto")
	jobsDir := newJobsDir(t)
	id, done := superviseInProcess(t, jobsDir, []string{"sh", "-c", "exit 4"}, time.Minute)
	<-done
	j := waitEnded(t, jobsDir, id)
	if j.ExitCode == nil || *j.ExitCode != 4 || j.Scope != "" {
		t.Errorf("exit %v scope %q, want exit 4 without a scope", j.ExitCode, j.Scope)
	}
	checkGroupGone(t, jobsDir, id)
}

func TestAdmitScopeFieldsReachRecord(t *testing.T) {
	withAdmit(t, 1234, "off")
	jobsDir := newJobsDir(t)
	id, done := superviseInProcess(t, jobsDir, []string{"true"}, time.Minute)
	<-done
	j := waitEnded(t, jobsDir, id)
	if j.MemoryMaxKB != 1234 || j.ScopeMode != "off" || j.Scope != "" || j.OOMKilled {
		t.Errorf("record = max %d mode %q scope %q oom %v", j.MemoryMaxKB, j.ScopeMode, j.Scope, j.OOMKilled)
	}
}

func TestNoAdmitLeavesScopeFieldsZero(t *testing.T) {
	jobsDir := newJobsDir(t)
	id, done := superviseInProcess(t, jobsDir, []string{"true"}, time.Minute)
	<-done
	j := waitEnded(t, jobsDir, id)
	if j.MemoryMaxKB != 0 || j.ScopeMode != "" || j.Scope != "" {
		t.Errorf("record = max %d mode %q scope %q, want zero", j.MemoryMaxKB, j.ScopeMode, j.Scope)
	}
}

// fakeCgroups points the cgroup readers at temp directories: a /proc with
// one process whose cgroup file holds line, and a cgroup filesystem root.
func fakeCgroups(t *testing.T, pid int, line string) (cgroupFS string) {
	t.Helper()
	proc, fs := t.TempDir(), t.TempDir()
	dir := filepath.Join(proc, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup"), []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldP, oldC := procRoot, cgroupRoot
	procRoot, cgroupRoot = proc, fs
	t.Cleanup(func() { procRoot, cgroupRoot = oldP, oldC })
	return fs
}

func killFile(t *testing.T, fs, path string) string {
	t.Helper()
	dir := filepath.Join(fs, path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cgroup.freeze", "cgroup.procs"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := filepath.Join(dir, "cgroup.kill")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestKillScopeWritesOnlyOwnUnit(t *testing.T) {
	jobsDir := newJobsDir(t)
	unit := scopeUnit("run-x", "j9")
	own := "/user.slice/user-1.slice/user@1.service/app.slice/" + unit + ".scope"
	foreign := []string{
		"/user.slice/user-1.slice/user@1.service/app.slice/herdr.service",
		"/user.slice/user-1.slice/user@1.service/app.slice/spindle-aabbccdd-j10.scope",
		"/user.slice/x" + unit + ".scope",
		"/user.slice/" + unit + ".scope/child",
		"/user.slice/../" + unit + ".scope",
		"/" + unit + ".scope/..",
		"",
	}
	for _, path := range foreign {
		fs := fakeCgroups(t, 77, "0::"+path)
		f := ""
		if path != "" && !strings.Contains(path, "..") {
			f = killFile(t, fs, path)
		}
		fakeBin(t, "systemctl", "echo called >> "+filepath.Join(fs, "systemctl.log"))
		if err := killScope(jobsDir, Job{ID: "j9", Run: "run-x", Scope: unit}, 77); err != nil {
			t.Errorf("path %q: %v", path, err)
		}
		if f != "" {
			if b, _ := os.ReadFile(f); len(b) != 0 {
				t.Errorf("path %q: cgroup.kill written: %q", path, b)
			}
		}
		if _, err := os.Stat(filepath.Join(fs, "systemctl.log")); err == nil {
			t.Errorf("path %q: systemctl called for a foreign cgroup", path)
		}
	}

	fs := fakeCgroups(t, 77, "0::"+own)
	f := killFile(t, fs, own)
	if err := killScope(jobsDir, Job{ID: "j9", Run: "run-x", Scope: unit}, 77); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); string(b) != "1" {
		t.Errorf("own cgroup.kill = %q, want 1", b)
	}
	// An empty unit and a missing process never write.
	if err := killScope(jobsDir, Job{ID: "j9"}, 77); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(f); string(b) != "1" {
		t.Errorf("cgroup.kill changed: %q", b)
	}
}

// Without cgroup.kill the frozen, checked scope is killed with systemctl,
// while it is frozen.
func TestKillScopeFallsBackToSystemctl(t *testing.T) {
	jobsDir := newJobsDir(t)
	unit := scopeUnit("run-x", "j9")
	own := "/user.slice/app.slice/" + unit + ".scope"
	fs := fakeCgroups(t, 78, "0::"+own)
	if err := os.MkdirAll(filepath.Join(fs, own), 0o755); err != nil { // no cgroup.kill
		t.Fatal(err)
	}
	for _, name := range []string{"cgroup.procs", "cgroup.freeze"} {
		if err := os.WriteFile(filepath.Join(fs, own, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(t.TempDir(), "args")
	fakeBin(t, "systemctl", `echo "$@" frozen=$(cat `+filepath.Join(fs, own, "cgroup.freeze")+`) > `+log)
	if err := killScope(jobsDir, Job{ID: "j9", Run: "run-x", Scope: unit}, 78); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if got, want := strings.TrimSpace(string(b)), "--user kill --signal=SIGKILL "+unit+".scope frozen=1"; got != want {
		t.Errorf("systemctl args = %q, want %q", got, want)
	}
	if b, _ := os.ReadFile(filepath.Join(fs, own, "cgroup.freeze")); string(b) != "0" {
		t.Errorf("cgroup.freeze = %q, want thawed (0)", b)
	}
}

// Without a freezer the scope is never killed whole: no systemctl call, and
// the processes die one by one.
func TestKillScopeNoFreezerKillsEach(t *testing.T) {
	f := newScopeFixture(t, 93)
	if err := os.Remove(filepath.Join(f.dir, "cgroup.freeze")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.dir, "cgroup.kill")); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "systemctl.log")
	fakeBin(t, "systemctl", "echo called >> "+log)
	own := spawn(t, tags(f.run, "s", f.rec.ID, ""), "sleep", uniqueSleep())
	f.procs(t, own.pid)
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("systemctl kill called on an unfrozen scope")
	}
	if !gone(own) {
		t.Error("the scope's process was not killed")
	}
}

// A failed freeze is logged and falls back to the per-pid path: no
// cgroup.kill after an unfrozen check.
func TestKillScopeFailedFreezeKillsEach(t *testing.T) {
	f := newScopeFixture(t, 94)
	freeze := filepath.Join(f.dir, "cgroup.freeze")
	if err := os.Remove(freeze); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(freeze, 0o755); err != nil { // opening it for writing fails
		t.Fatal(err)
	}
	var logBuf strings.Builder
	old := guardLog
	guardLog = &logBuf
	t.Cleanup(func() { guardLog = old })
	own := spawn(t, tags(f.run, "s", f.rec.ID, ""), "sleep", uniqueSleep())
	f.procs(t, own.pid)
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, "cgroup.kill"); got != "" {
		t.Errorf("cgroup.kill written (%q) after a failed freeze", got)
	}
	if !gone(own) {
		t.Error("the scope's process was not killed")
	}
	if !strings.Contains(logBuf.String(), "cannot freeze scope") {
		t.Errorf("failed freeze not logged: %q", logBuf.String())
	}
}

func TestScopeStatsPeakIgnoresPageCache(t *testing.T) {
	unit := scopeUnit("run-x", "j9")
	path := "/app.slice/" + unit + ".scope"
	fs := fakeCgroups(t, 79, "0::"+path)
	dir := filepath.Join(fs, path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mb := func(n int64) string { return strconv.FormatInt(n<<20, 10) }
	write("memory.stat", "anon "+mb(100)+"\nfile "+mb(4000)+"\nshmem "+mb(50)+"\nkernel 1\n")
	write("memory.events", "low 0\nhigh 0\nmax 3\noom 0\noom_kill 0\n")
	s := newScopeStats(79, unit)
	s.sample()
	if got, want := s.peakKB, int64(150<<10); got != want {
		t.Errorf("peak = %d KB, want %d (anon + shmem, not file)", got, want)
	}
	// A lower later sample keeps the peak; oom_kill is the last value.
	write("memory.stat", "anon "+mb(10)+"\nfile "+mb(4000)+"\nshmem "+mb(5)+"\n")
	write("memory.events", "oom_kill 2\n")
	s.sample()
	if s.peakKB != 150<<10 || s.oomKill != 2 {
		t.Errorf("peak %d oom %d, want %d and 2", s.peakKB, s.oomKill, 150<<10)
	}
	// The cgroup is gone: the last values stay.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	s.sample()
	if s.peakKB != 150<<10 || s.oomKill != 2 {
		t.Errorf("after removal peak %d oom %d", s.peakKB, s.oomKill)
	}
}

func TestScopeStatsIgnoresForeignCgroup(t *testing.T) {
	fs := fakeCgroups(t, 80, "0::/app.slice/herdr.service")
	dir := filepath.Join(fs, "app.slice/herdr.service")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "memory.stat"), []byte("anon 9999999999\nshmem 1\n"), 0o644)
	s := newScopeStats(80, "spindle-aabbccdd-j9")
	s.sample()
	if s.peakKB != 0 {
		t.Errorf("peak = %d from a cgroup that is not the job's scope", s.peakKB)
	}
}

// userManager skips the test unless a user systemd session can start scopes
// and enforce a memory cap, and registers a cleanup that stops unit by name.
func userManager(t *testing.T, unit string) {
	t.Helper()
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("no systemd-run")
	}
	probe := scopeUnit("probe-"+strconv.Itoa(os.Getpid()), "jprobe")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemd-run", "--user", "--scope", "--quiet", "--unit", probe,
		"-p", "MemoryMax=64M", "--", "sh", "-c",
		`cat /sys/fs/cgroup$(sed -n 's/^0:://p' /proc/self/cgroup)/memory.max`).Output()
	if err != nil {
		t.Skipf("no user systemd session: %v", err)
	}
	if strings.TrimSpace(string(out)) != "67108864" {
		t.Skipf("user manager does not enforce MemoryMax (memory.max = %q)", strings.TrimSpace(string(out)))
	}
	t.Cleanup(func() {
		for _, verb := range []string{"stop", "reset-failed"} {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			exec.CommandContext(c, "systemctl", "--user", verb, unit+".scope").Run()
			cancel()
		}
	})
}

func TestScopeOOMKillRecorded(t *testing.T) {
	jobsDir := newJobsDir(t)
	id := "joom" + strconv.FormatInt(time.Now().UnixNano()%1e9, 36)
	unit := scopeUnit("", id)
	userManager(t, unit)
	withAdmit(t, 50<<10, "on")
	// The shell is the scope's main process and the allocator its child, so
	// the kernel kills the child and OOMPolicy=stop then ends the shell with
	// SIGTERM (143); the sleep keeps the shell alive until that happens.
	argv := []string{"sh", "-c", `"$@"; sleep 20`, "sh",
		"env", "SPINDLE_TEST_MEM=300", "SPINDLE_TEST_HOLD_MS=10000", os.Args[0], "-test.run=^$"}
	self := os.Getpid()
	writeJob(t, jobsDir, Job{
		ID: id, Argv: argv, Dir: jobsDir, Budget: time.Minute, Started: time.Now(),
		SupervisorPID: self, SupervisorStart: procStart(self), Log: filepath.Join(jobsDir, id+".log"),
	})
	done := make(chan int, 1)
	go func() { done <- Supervise(context.Background(), jobsDir, id) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("supervise did not return")
	}
	j := waitEnded(t, jobsDir, id)
	checkGroupGone(t, jobsDir, id)
	if j.Scope != unit {
		t.Errorf("Scope = %q, want %q", j.Scope, unit)
	}
	code := -1
	if j.ExitCode != nil {
		code = *j.ExitCode
	}
	if code != 143 {
		t.Errorf("exit = %d, want 143 (scope stopped by OOMPolicy=stop); log:\n%s", code, readFile(t, j.Log))
	}
	if j.Stopped {
		t.Error("Stopped = true for an out-of-memory exit")
	}
	if !j.OOMKilled {
		t.Errorf("OOMKilled = false; log:\n%s", readFile(t, j.Log))
	}
	if !strings.Contains(readFile(t, j.Log), "oom-killed at 51200 KB") {
		t.Errorf("log lacks the oom line:\n%s", readFile(t, j.Log))
	}
	if out, _ := exec.Command("systemctl", "--user", "list-units", "--all", "--no-legend", unit+".scope").Output(); strings.Contains(string(out), unit) {
		t.Errorf("scope still loaded after reset-failed: %s", out)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Stop on a job in a real scope ends it, its untagged setsid descendant
// included, and leaves no scope behind.
func TestStopEndsScope(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid missing")
	}
	jobsDir := newJobsDir(t)
	// The job id is only known after Start, so register the cleanup per
	// record once it exists.
	t.Setenv("SPINDLE_TEST_ADMIT", "scope")
	probeUnit := scopeUnit("run-x", "jprobe")
	userManager(t, probeUnit)
	orphan, main := uniqueSleep(), uniqueSleep()
	job := startJob(t, jobsDir, time.Minute, "sh", "-c",
		"setsid env -i sleep "+orphan+" </dev/null >/dev/null 2>&1 & sleep "+main)
	unit := scopeUnit("run-x", job.ID)
	t.Cleanup(func() {
		for _, verb := range []string{"stop", "reset-failed"} {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			exec.CommandContext(c, "systemctl", "--user", verb, unit+".scope").Run()
			cancel()
		}
	})
	t.Cleanup(func() { reapJobProcs(t, "run-x", job.ID) })
	waitFor(t, "scope recorded", func() bool {
		j, _ := Get(jobsDir, job.ID)
		return j.Scope == unit && j.PID > 0
	})
	// Both sleeps run before Stop, so it always races the scope's removal
	// the same way: every process ends and systemd removes the cgroup.
	for _, name := range []string{orphan, main} {
		waitFor(t, "sleep "+name+" running", func() bool {
			procs, _ := listProcs()
			for _, p := range procs {
				if len(p.Argv) == 2 && p.Argv[0] == "sleep" && p.Argv[1] == name {
					return true
				}
			}
			return false
		})
	}
	if err := Stop(jobsDir, job.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	j := waitEnded(t, jobsDir, job.ID)
	if !j.Stopped {
		t.Errorf("job not stopped: %+v", j)
	}
	procs, _ := listProcs()
	for _, p := range procs {
		if len(p.Argv) == 2 && p.Argv[0] == "sleep" && (p.Argv[1] == orphan || p.Argv[1] == main) {
			t.Errorf("sleep %s still runs (pid %d)", p.Argv[1], p.PID)
		}
	}
}

// systemd removes a scope when its last process exits, so Stop can find the
// cgroup gone, or half gone, at any step. None of these is an error.
func TestKillScopeMissingScopeIsNotAnError(t *testing.T) {
	f := newScopeFixture(t, 95)
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatalf("scope dir missing: %v", err)
	}
	// The directory is there but cgroup.procs is not.
	f = newScopeFixture(t, 96)
	if err := os.Remove(filepath.Join(f.dir, "cgroup.procs")); err != nil {
		t.Fatal(err)
	}
	var logBuf strings.Builder
	old := guardLog
	guardLog = &logBuf
	t.Cleanup(func() { guardLog = old })
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatalf("cgroup.procs missing: %v", err)
	}
	if n := strings.Count(logBuf.String(), "\n"); n > 1 {
		t.Errorf("logged %d lines, want at most 1: %q", n, logBuf.String())
	}
}

// cgroup.procs vanishes after the first listing: the scope ended, nothing is
// killed or reported. A child cgroup's cgroup.procs is a FIFO, so the first
// listing blocks on it after it read the top file; the test then removes the
// top file and lets the listing go on. The order is fixed, not timed.
func TestKillScopeProcsVanishAfterListing(t *testing.T) {
	f := newScopeFixture(t, 97)
	child := filepath.Join(f.dir, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(child, "cgroup.procs")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		w, err := os.OpenFile(fifo, os.O_WRONLY, 0) // returns once the listing reads the child
		if err != nil {
			return
		}
		os.Remove(filepath.Join(f.dir, "cgroup.procs"))
		w.Close()
	}()
	errc := make(chan error, 1)
	go func() { errc <- killScopePath(f.jobsDir, f.rec, f.path) }()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("procs vanished after the listing: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("killScopePath blocked")
	}
	<-released
	if got := f.read(t, "cgroup.kill"); got != "" {
		t.Errorf("cgroup.kill written (%q) for an ended scope", got)
	}
}

func TestOwnScopePathRejectsUncleanPaths(t *testing.T) {
	unit := scopeUnit("run-x", "j9")
	for path, want := range map[string]bool{
		"/a/" + unit + ".scope":      true,
		"/a/../" + unit + ".scope":   false,
		"/a//" + unit + ".scope":     false,
		"a/" + unit + ".scope":       false,
		"/a/x" + unit + ".scope":     false,
		"/a/" + unit + ".scope/c":    false,
		"/a/" + unit + ".scope.mine": false,
	} {
		if got := ownScopePath(path, unit); got != want {
			t.Errorf("ownScopePath(%q) = %v, want %v", path, got, want)
		}
	}
	if ownScopePath("/a/.scope", "") {
		t.Error("empty unit accepted")
	}
}

// scopeFixture is a fake cgroup tree holding one scope, its procs file, and a
// job record whose scope it is.
type scopeFixture struct {
	jobsDir, run string
	rec          Job
	path, dir    string
}

func newScopeFixture(t *testing.T, pid int) scopeFixture {
	t.Helper()
	f := scopeFixture{jobsDir: newJobsDir(t), run: uniqueRun(t)}
	f.rec = Job{ID: "jsc1", Run: f.run, Step: "s", Started: time.Now()}
	f.rec.Scope = scopeUnit(f.run, f.rec.ID)
	f.path = "/user.slice/app.slice/" + f.rec.Scope + ".scope"
	fs := fakeCgroups(t, pid, "0::"+f.path)
	killFile(t, fs, f.path)
	f.dir = filepath.Join(fs, f.path)
	return f
}

func (f scopeFixture) procs(t *testing.T, pids ...int) {
	t.Helper()
	var b strings.Builder
	for _, p := range pids {
		b.WriteString(strconv.Itoa(p) + "\n")
	}
	if err := os.WriteFile(filepath.Join(f.dir, "cgroup.procs"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f scopeFixture) read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestKillScopeCleanScopeFreezesChecksKillsThaws(t *testing.T) {
	f := newScopeFixture(t, 90)
	own := spawn(t, tags(f.run, "s", f.rec.ID, ""), "sleep", uniqueSleep())
	untagged := spawn(t, nil, "sleep", uniqueSleep())
	f.procs(t, own.pid, untagged.pid)
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, "cgroup.kill"); got != "1" {
		t.Errorf("cgroup.kill = %q, want 1 for a clean scope", got)
	}
	if got := f.read(t, "cgroup.freeze"); got != "0" {
		t.Errorf("cgroup.freeze = %q, want thawed (0)", got)
	}
}

// A nested job's supervisor inside the scope survives: no cgroup.kill, and
// only the allowed processes are killed one by one.
func TestKillScopeSparesNestedAliveJob(t *testing.T) {
	f := newScopeFixture(t, 91)
	_, nestedSup := aliveJob(t, f.jobsDir, "jnest1", f.run, "inner")
	nested := spawn(t, tags(f.run, "inner", "jnest1", ""), "sleep", uniqueSleep())
	own := spawn(t, tags(f.run, "s", f.rec.ID, ""), "sleep", uniqueSleep())
	untagged := spawn(t, nil, "sleep", uniqueSleep())
	f.procs(t, nested.pid, own.pid, untagged.pid)
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, "cgroup.kill"); got != "" {
		t.Errorf("cgroup.kill written (%q) with a nested alive job inside", got)
	}
	if !gone(own) || !gone(untagged) {
		t.Errorf("allowed processes survive: own alive=%v untagged alive=%v", own.alive(), untagged.alive())
	}
	if !nested.alive() || !nestedSup.alive() {
		t.Errorf("nested job killed: process alive=%v supervisor alive=%v", nested.alive(), nestedSup.alive())
	}
	if got := f.read(t, "cgroup.freeze"); got != "0" {
		t.Errorf("cgroup.freeze = %q, want frozen then thawed (0) around the per-pid kills", got)
	}
}

// The test process itself (and so every ancestor guard case) in the scope:
// no scope kill, thawed.
func TestKillScopeSparesGuardedProcess(t *testing.T) {
	f := newScopeFixture(t, 92)
	own := spawn(t, tags(f.run, "s", f.rec.ID, ""), "sleep", uniqueSleep())
	f.procs(t, os.Getpid(), own.pid)
	var logBuf strings.Builder
	old := guardLog
	guardLog = &logBuf
	t.Cleanup(func() { guardLog = old })
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, "cgroup.kill"); got != "" {
		t.Errorf("cgroup.kill written (%q) with a guarded process inside", got)
	}
	if !gone(own) {
		t.Error("the allowed process was not killed")
	}
	if !strings.Contains(logBuf.String(), "refused to signal") {
		t.Errorf("guard refusal not logged: %q", logBuf.String())
	}
	if got := f.read(t, "cgroup.freeze"); got != "" {
		t.Errorf("cgroup.freeze written (%q) with a guarded process inside: it would freeze the stopper", got)
	}
}

// The test process's own cgroup is the scope (a stopper inside the scope,
// though cgroup.procs does not list it): never frozen, never killed whole.
func TestKillScopeNeverFreezesStopper(t *testing.T) {
	f := newScopeFixture(t, os.Getpid())
	own := spawn(t, tags(f.run, "s", f.rec.ID, ""), "sleep", uniqueSleep())
	f.procs(t, own.pid)
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, "cgroup.freeze"); got != "" {
		t.Errorf("cgroup.freeze written (%q) with the stopper inside the scope", got)
	}
	if got := f.read(t, "cgroup.kill"); got != "" {
		t.Errorf("cgroup.kill written (%q) with the stopper inside the scope", got)
	}
	if !gone(own) {
		t.Error("the allowed process was not killed")
	}
}

// A record naming another unit than the job's own writes nothing and kills
// nothing, even when the path matches the forged name.
func TestKillScopeForeignUnitIsRefused(t *testing.T) {
	f := newScopeFixture(t, 95)
	foreign := scopeUnit(f.run, "jother")
	path := "/user.slice/app.slice/" + foreign + ".scope"
	killFile(t, cgroupRoot, path)
	victim := spawn(t, tags(f.run, "s", "jother", ""), "sleep", uniqueSleep())
	dir := filepath.Join(cgroupRoot, path)
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(strconv.Itoa(victim.pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.rec.Scope = foreign // the record's own unit is scopeUnit(run, "jsc1")
	if err := killScopePath(f.jobsDir, f.rec, path); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cgroup.freeze", "cgroup.kill"} {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); len(b) != 0 {
			t.Errorf("%s written (%q) for a foreign unit", name, b)
		}
	}
	if gone(victim) {
		t.Error("a process of the foreign scope was killed")
	}
}

// A stopper running inside a real scope kills it without freezing itself:
// it returns, and the scope's other process dies.
func TestKillScopeStopperInsideRealScope(t *testing.T) {
	jobsDir := newJobsDir(t)
	id := "jks" + strconv.FormatInt(time.Now().UnixNano()%1e9, 36)
	run := uniqueRun(t)
	unit := scopeUnit(run, id)
	userManager(t, unit)
	tmp := t.TempDir()
	pidFile, out := filepath.Join(tmp, "pid"), filepath.Join(tmp, "out")
	stopper := spawn(t, []string{"SPINDLE_TEST_KILL_SCOPE=" + unit, "SPINDLE_TEST_KILL_SCOPE_ID=" + id, "SPINDLE_TEST_KILL_SCOPE_RUN=" + run,
		"SPINDLE_TEST_KILL_SCOPE_DIR=" + jobsDir, "SPINDLE_TEST_KILL_SCOPE_OUT=" + out},
		"systemd-run", "--user", "--scope", "--quiet", "--unit", unit, "--",
		"sh", "-c", `sleep `+uniqueSleep()+` & echo $! > `+pidFile+`; exec "$0" -test.run=^$`, os.Args[0])
	var victim *proc
	waitFor(t, "victim pid", func() bool {
		b, err := os.ReadFile(pidFile)
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || n <= 1 {
			return false
		}
		victim = &proc{pid: n, start: procStart(n)}
		return true
	})
	spawnedMu.Lock()
	spawned = append(spawned, victim) // TestMain's leak check sees it too
	spawnedMu.Unlock()
	t.Cleanup(func() {
		if victim.pid > 1 && procStart(victim.pid) == victim.start {
			syscall.Kill(victim.pid, syscall.SIGKILL)
		}
		if !waitUntil(5*time.Second, func() bool { return !victim.alive() }) {
			t.Errorf("victim %d outlived the test", victim.pid)
		}
	})
	select {
	case <-stopper.done:
	case <-time.After(20 * time.Second):
		// Thaw it so the cleanups can end it.
		if path, ok := cgroupPathOf(stopper.pid); ok && ownScopePath(path, unit) {
			writeCgroupFile(filepath.Join(cgroupRoot, path, "cgroup.freeze"), "0")
		}
		t.Fatal("the stopper inside the scope hung (it froze itself)")
	}
	if got := strings.TrimSpace(readFile(t, out)); !strings.HasPrefix(got, "ok ") || !strings.HasSuffix(got, unit+".scope") {
		t.Errorf("stopper result = %q, want ok and a path in the scope", got)
	}
	if !waitUntil(5*time.Second, func() bool { return !victim.alive() }) {
		t.Error("the scope's other process survived")
	}
}

// Stop ends a job's scope: with the descendant sweep finding nothing, the
// scope's cgroup.kill is still written. Fake /proc and cgroup roots.
func TestStopWritesScopeKill(t *testing.T) {
	jobsDir := newJobsDir(t)
	run := uniqueRun(t)
	child := spawn(t, tags(run, "s", "jsc2", ""), "sleep", uniqueSleep())
	rec := Job{ID: "jsc2", Run: run, Step: "s", Started: time.Now(), PID: child.pid, PGID: child.pid,
		ChildStart: child.start, Log: filepath.Join(jobsDir, "jsc2.log")}
	rec.Scope = scopeUnit(run, rec.ID)
	path := "/user.slice/app.slice/" + rec.Scope + ".scope"
	fs := fakeCgroups(t, child.pid, "0::"+path)
	kill := killFile(t, fs, path)
	writeJob(t, jobsDir, rec)
	oldList := procLister
	procLister = func() ([]TagProc, error) { return nil, nil }
	t.Cleanup(func() { procLister = oldList })
	if err := Stop(jobsDir, rec.ID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if b, _ := os.ReadFile(kill); string(b) != "1" {
		t.Errorf("cgroup.kill = %q after Stop, want 1", b)
	}
	if !gone(child) {
		t.Error("child still alive")
	}
}

// scopeRecord writes a job record that owns scope unit.
func scopeRecord(t *testing.T, dir, id, run, step string, ended bool) (Job, string) {
	t.Helper()
	var j Job
	if ended {
		j = endedJob(t, dir, id, run, step, time.Now().Add(-10*time.Second))
	} else {
		j, _ = aliveJob(t, dir, id, run, step)
	}
	j.Scope = scopeUnit(run, id)
	writeJob(t, dir, j)
	return j, "/user.slice/app.slice/" + j.Scope + ".scope"
}

func pids(procs []TagProc) []int {
	var out []int
	for _, p := range procs {
		out = append(out, p.PID)
	}
	slices.Sort(out)
	return out
}

func TestTaggedSelectsScopeMembers(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	j, path := scopeRecord(t, dir, "jsm1", run, "s1", true)
	aliveJob(t, dir, "jother", run, "s2")
	bad := Job{ID: "jsm2", Run: run, Step: "s1", Started: time.Now().Add(-time.Minute), Scope: "spindle-ffffffff-jsm2",
		Log: filepath.Join(dir, "jsm2.log")}
	ended := time.Now()
	code := 0
	bad.Ended, bad.ExitCode = &ended, &code
	writeJob(t, dir, bad)
	table := []TagProc{
		{PID: 5001, Start: "1", cgroup: path},
		{PID: 5002, Start: "1", cgroup: "/a/x" + j.Scope + ".scope"},
		{PID: 5003, Start: "1", cgroup: path + "/child"},
		{PID: 5004, Start: "1", cgroup: "/a/" + scopeUnit(run, "jzzz") + ".scope"},
		{PID: 5005, Start: "1", cgroup: "/user.slice/app.slice/herdr.service"},
		{PID: 5006, Start: "1", Run: run, Step: "s2", Job: "jother", cgroup: path},
		{PID: 5007, Start: "1", cgroup: "/a/../a/" + j.Scope + ".scope"},
		{PID: 5008, Start: "1", cgroup: "/a/spindle-ffffffff-jsm2.scope"},
	}
	s, _ := fakeTable(t, &table)
	for name, sel := range map[string]Selector{"job": {Job: "jsm1"}, "step": {Run: run, Step: "s1"}} {
		got, err := Tagged(dir, sel)
		if err != nil || !slices.Equal(pids(got), []int{5001}) {
			t.Errorf("%s selector: got %v, %v; want [5001]", name, pids(got), err)
		}
	}
	got, _ := Tagged(dir, Selector{Job: "jsm2"})
	if len(got) != 0 {
		t.Errorf("record with a foreign scope selected %v", pids(got))
	}
	if _, err := KillTagged(dir, Selector{Job: "jsm1"}, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	for _, e := range s.list {
		if !strings.HasPrefix(e, "5001:") {
			t.Errorf("signalled %s, only 5001 may be", e)
		}
	}
	if len(s.list) == 0 {
		t.Error("the scope member was not signalled")
	}
}

func TestGuardRefusesSelfInScope(t *testing.T) {
	dir, run := newJobsDir(t), uniqueRun(t)
	_, path := scopeRecord(t, dir, "jsg1", run, "s1", true)
	table := []TagProc{{PID: os.Getpid(), Start: procStart(os.Getpid()), cgroup: path}}
	s, logBuf := fakeTable(t, &table)
	if got, _ := Tagged(dir, Selector{Job: "jsg1"}); len(got) != 1 {
		t.Fatalf("self not selected by scope: %v", got)
	}
	n, err := KillTagged(dir, Selector{Job: "jsg1"}, time.Millisecond)
	if err != nil || n != 0 || len(s.list) != 0 || !strings.Contains(logBuf.String(), "refused to signal") {
		t.Errorf("n=%d err=%v signals=%v log=%q", n, err, s.list, logBuf)
	}
}

func TestSweepScopeMembers(t *testing.T) {
	steps := map[string]StepEnd{"s1": {Ended: time.Now()}}
	t.Run("untagged member of an ended job dies", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		_, path := scopeRecord(t, dir, "jsw1", run, "s1", true)
		table := []TagProc{{PID: 5101, Start: "1", cgroup: path, started: time.Now().Add(-time.Minute)}}
		s, _ := fakeTable(t, &table)
		got, err := SweepTagged(dir, run, steps, false, nil)
		if err != nil || got["s1"] != 1 || len(s.list) == 0 || !strings.HasPrefix(s.list[0], "5101:") {
			t.Errorf("got %v, %v, signals %v", got, err, s.list)
		}
	})
	t.Run("untagged member of an alive job is spared", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		_, path := scopeRecord(t, dir, "jsw2", run, "s1", false)
		table := []TagProc{{PID: 5102, Start: "1", cgroup: path}}
		s, _ := fakeTable(t, &table)
		got, _ := SweepTagged(dir, run, steps, true, nil)
		if len(got) != 0 || len(s.list) != 0 {
			t.Errorf("got %v, signals %v", got, s.list)
		}
	})
	t.Run("foreign cgroup is not a member", func(t *testing.T) {
		dir, run := newJobsDir(t), uniqueRun(t)
		scopeRecord(t, dir, "jsw3", run, "s1", true)
		table := []TagProc{{PID: 5103, Start: "1", cgroup: "/user.slice/app.slice/herdr.service"}}
		s, _ := fakeTable(t, &table)
		got, _ := SweepTagged(dir, run, steps, true, nil)
		if len(got) != 0 || len(s.list) != 0 {
			t.Errorf("got %v, signals %v", got, s.list)
		}
	})
}

// A cancelled context ends the probe at once, with no fallback line.
func TestProbeEndsOnCancel(t *testing.T) {
	fakeBin(t, "systemd-run", "exec sleep 20")
	ctx, cancel := context.WithCancel(t.Context())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	var log strings.Builder
	start := time.Now()
	cmd, unit := buildChild(ctx, Job{ID: "j1x", Run: "r", Argv: []string{"sleep", "1"}}, "on", 100, &log)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("probe took %v after cancel", d)
	}
	if unit != "" || cmd.Args[0] != "sleep" || log.Len() != 0 {
		t.Errorf("unit %q args %q log %q, want a plain child and no log", unit, cmd.Args, log.String())
	}
}

// A failed probe resets its own unit, by exact name.
func TestFailedProbeResetsProbeUnit(t *testing.T) {
	fs := t.TempDir()
	fakeBin(t, "systemd-run", "exit 1")
	fakeBin(t, "systemctl", `echo "$@" >> `+filepath.Join(fs, "ctl.log"))
	unit := scopeUnit("r", "j1x")
	buildChild(t.Context(), Job{ID: "j1x", Run: "r", Argv: []string{"sleep", "1"}}, "auto", 100, io.Discard)
	b, _ := os.ReadFile(filepath.Join(fs, "ctl.log"))
	if want := "--user reset-failed " + unit + "-probe.scope"; !strings.Contains(string(b), want) {
		t.Errorf("systemctl calls %q, want %q", b, want)
	}
}

// cgroup.procs of child cgroups count: the freezer and cgroup.kill act on
// the whole subtree, so the guard and the other-job rule must see it.
func TestKillScopeSeesChildCgroupProcs(t *testing.T) {
	f := newScopeFixture(t, 93)
	_, nestedSup := aliveJob(t, f.jobsDir, "jnest2", f.run, "inner")
	nested := spawn(t, tags(f.run, "inner", "jnest2", ""), "sleep", uniqueSleep())
	own := spawn(t, tags(f.run, "s", f.rec.ID, ""), "sleep", uniqueSleep())
	f.procs(t, own.pid)
	child := filepath.Join(f.dir, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "cgroup.procs"), []byte(strconv.Itoa(nested.pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := killScopePath(f.jobsDir, f.rec, f.path); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, "cgroup.kill"); got != "" {
		t.Errorf("cgroup.kill written (%q) with another job's process in a child cgroup", got)
	}
	if !nested.alive() || !nestedSup.alive() {
		t.Error("nested job killed")
	}
	if !gone(own) {
		t.Error("own process not killed")
	}
}

// Stop finds the scope through the user manager when the child is gone.
func TestStopGoneChildKillsScopeViaSystemd(t *testing.T) {
	f := newScopeFixture(t, 94)
	f.procs(t)
	fakeBin(t, "systemctl", `echo `+f.path)
	f.rec.PID, f.rec.ChildStart, f.rec.PGID = 1<<30, "stale", 0
	f.rec.SupervisorPID = 0
	writeJob(t, f.jobsDir, f.rec)
	if err := Stop(f.jobsDir, f.rec.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, "cgroup.kill"); got != "1" {
		t.Errorf("cgroup.kill = %q, want 1: the scope was not killed", got)
	}
}

func TestScopePathViaSystemdRejectsForeign(t *testing.T) {
	unit := scopeUnit("run-x", "j9")
	fakeBin(t, "systemctl", `echo /user.slice/herdr.service`)
	if got := scopePathViaSystemd(unit); got != "" {
		t.Errorf("foreign path accepted: %q", got)
	}
	fakeBin(t, "systemctl", `echo /user.slice/`+unit+`.scope`)
	if got := scopePathViaSystemd(unit); got != "/user.slice/"+unit+".scope" {
		t.Errorf("own path = %q", got)
	}
}
