package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/workspace"
)

// envExclusive lists the exclusive names a job holds plus the ones its
// parent holds: sorted, comma-separated. A nested job reads it to know which
// of its names are already held by the job that started it.
const envExclusive = "SPINDLE_EXCLUSIVE"

// hostDir gives the per-user directory that holds the exclusive lock files.
// Tests replace it.
var hostDir = workspace.HostDir

// exclusivePoll is how often a job waiting for an exclusive lock tries again.
var exclusivePoll = 2 * time.Second

var exclusiveName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ValidExclusive reports whether arg is a name (1-64 characters of
// [a-z0-9._-] starting with a letter or digit) or an absolute, clean path.
func ValidExclusive(arg string) bool {
	if filepath.IsAbs(arg) {
		return filepath.Clean(arg) == arg
	}
	return exclusiveName.MatchString(arg)
}

// exclusivePath maps a name to <hostDir>/exclusive/<name>.lock and returns an
// absolute path unchanged.
func exclusivePath(arg string) (string, error) {
	if !ValidExclusive(arg) {
		return "", fmt.Errorf("jobs: invalid exclusive name %q", arg)
	}
	if filepath.IsAbs(arg) {
		return arg, nil
	}
	dir, err := exclusiveDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, arg+".lock"), nil
}

// exclusiveDir returns <hostDir>/exclusive, created when missing.
func exclusiveDir() (string, error) {
	host, err := hostDir()
	if err != nil {
		return "", fmt.Errorf("jobs: exclusive: host directory: %w", err)
	}
	dir := filepath.Join(host, "exclusive")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("jobs: exclusive: create %s: %w", dir, err)
	}
	return dir, nil
}

// splitInherited sorts the requested names: those found in inherited
// (comma-separated) while parentAlive go to inh, the rest to lock. Both are
// sorted.
func splitInherited(requested []string, inherited string, parentAlive bool) (lock, inh []string) {
	held := map[string]bool{}
	if parentAlive {
		for _, n := range splitNames(inherited) {
			held[n] = true
		}
	}
	for _, n := range requested {
		if held[n] {
			inh = append(inh, n)
		} else {
			lock = append(lock, n)
		}
	}
	slices.Sort(lock)
	slices.Sort(inh)
	return lock, inh
}

// splitNames parses a comma-separated list, dropping empty items.
func splitNames(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// withExclusive returns env with SPINDLE_EXCLUSIVE replaced by the sorted,
// deduplicated union of names (dropped when there are none).
func withExclusive(env []string, names ...[]string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); name != envExclusive {
			out = append(out, kv)
		}
	}
	var all []string
	for _, n := range names {
		all = append(all, n...)
	}
	slices.Sort(all)
	all = slices.Compact(all)
	if len(all) > 0 {
		out = append(out, envExclusive+"="+strings.Join(all, ","))
	}
	return out
}

// holderNote says who holds an exclusive lock. It is read only while the
// lock is busy, so a stale note does no harm.
type holderNote struct {
	Job   string    `json:"job"`
	Run   string    `json:"run"`
	Step  string    `json:"step"`
	PID   int       `json:"pid"`
	Since time.Time `json:"since"`
}

// holderPath is where the note for arg is kept: next to a named lock, in
// <hostDir>/exclusive/by-path for an absolute path (never next to a foreign
// file).
func holderPath(arg, lock string) (string, error) {
	if !filepath.IsAbs(arg) {
		return strings.TrimSuffix(lock, ".lock") + ".holder", nil
	}
	dir, err := exclusiveDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "by-path")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("jobs: exclusive: create %s: %w", dir, err)
	}
	sum := sha256.Sum256([]byte(arg))
	return filepath.Join(dir, hex.EncodeToString(sum[:])[:16]+".holder"), nil
}

// writeHolder writes the note atomically: a temp file, then rename.
func writeHolder(path string, n holderNote) error {
	b, err := json.Marshal(n)
	if err != nil {
		return fmt.Errorf("jobs: encode holder note: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".holder-*")
	if err != nil {
		return fmt.Errorf("jobs: write holder note: %w", err)
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	if err := f.Close(); werr == nil {
		werr = err
	}
	if werr != nil {
		os.Remove(tmp)
		return fmt.Errorf("jobs: write holder note: %w", werr)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("jobs: write holder note: %w", err)
	}
	return nil
}

// busyReason explains a wait on arg from its holder note, if one is readable
// and its supervisor still runs.
func busyReason(arg, notePath string) string {
	if b, err := os.ReadFile(notePath); err == nil {
		var h holderNote
		if json.Unmarshal(b, &h) == nil && h.Job != "" && pidAlive(h.PID) {
			return fmt.Sprintf("waiting for exclusive %q held by job %s, step %s", arg, h.Job, h.Step)
		}
	}
	return fmt.Sprintf("waiting for exclusive %q held by another process", arg)
}

// takeExclusive takes every exclusive lock of job in lock-path order,
// polling while one is busy. release removes the notes written and unlocks;
// it is always valid and the caller defers it, so the locks last until the
// supervisor returns (the kernel drops them if it dies first). done is true
// when the job ended here: code and err are what supervise returns.
func takeExclusive(ctx context.Context, jobsDir string, job Job, log *os.File) (release func(), code int, done bool, err error) {
	type target struct{ arg, lock string }
	var targets []target
	var notes []string
	var unlocks []func()
	release = func() {
		for _, n := range notes {
			os.Remove(n)
		}
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
	deny := func(cause error) (func(), int, bool, error) {
		fmt.Fprintf(log, "spindle: exclusive: %v\n", cause)
		msg := cause.Error()
		if err := update(jobsDir, job.ID, func(j *Job) { j.Error = msg }); err != nil {
			return release, 1, true, err
		}
		return release, admitDeniedExitCode, true, endJob(jobsDir, job.ID, admitDeniedExitCode, 0, 0)
	}

	seen := map[string]bool{}
	for _, arg := range job.Exclusive {
		p, err := exclusivePath(arg)
		if err != nil {
			return deny(err)
		}
		if !seen[p] {
			seen[p] = true
			targets = append(targets, target{arg, p})
		}
	}
	slices.SortFunc(targets, func(a, b target) int { return strings.Compare(a.lock, b.lock) })

	after := idleAfterOf(&job)
	w := &idleWatch{jobsDir: jobsDir, id: job.ID, hook: OnIdle}
	for _, t := range targets {
		note, err := holderPath(t.arg, t.lock)
		if err != nil {
			return deny(err)
		}
		var waitStart time.Time
		reason, idle := "", false
		for {
			unlock, ok, err := flock.TryLock(t.lock)
			if err != nil {
				w.clear()
				return deny(err)
			}
			if ok {
				unlocks = append(unlocks, unlock)
				break
			}
			now := time.Now()
			if waitStart.IsZero() {
				waitStart = now
				if err := update(jobsDir, job.ID, func(j *Job) {
					if j.QueuedAt == nil {
						j.QueuedAt = &now
					}
				}); err != nil {
					return release, 1, true, err
				}
			}
			if r := busyReason(t.arg, note); r != reason {
				reason = r
				if err := SetQueueReason(&job, reason); err != nil {
					return release, 1, true, err
				}
			}
			if !idle && after > 0 && now.Sub(waitStart) >= after {
				st := &IdleState{Since: waitStart, WaitsOn: reason}
				if err := update(jobsDir, job.ID, func(j *Job) { j.Idle = st }); err == nil {
					idle = true
				}
			}
			if idle && w.hook != nil && !w.busy() {
				if j, err := Get(jobsDir, job.ID); err == nil && j.Idle != nil {
					w.inflight = callHookAsync("OnIdle", w.hook, j)
				}
			}
			select {
			case <-ctx.Done():
				w.clear()
				if _, err := markStoppedIfCancelled(ctx, jobsDir, job.ID); err != nil {
					return release, 1, true, err
				}
				fmt.Fprintf(log, "spindle: stopped while waiting for exclusive %q\n", t.arg)
				return release, stoppedExitCode, true, endJob(jobsDir, job.ID, stoppedExitCode, 0, 0)
			case <-time.After(exclusivePoll):
			}
		}
		if idle {
			w.clear()
		}
		if reason != "" {
			if err := SetQueueReason(&job, ""); err != nil {
				return release, 1, true, err
			}
		}
		if err := writeHolder(note, holderNote{Job: job.ID, Run: job.Run, Step: job.Step, PID: os.Getpid(), Since: time.Now()}); err != nil {
			fmt.Fprintf(log, "spindle: exclusive: %v\n", err)
		} else {
			notes = append(notes, note)
		}
	}
	return release, 0, false, nil
}
