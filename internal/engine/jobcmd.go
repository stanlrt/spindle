package engine

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/state"
)

// defaultJobWait is how long `spindle wait <job>...` waits by default.
const defaultJobWait = 100 * time.Second

// defaultWakeWait is how long `spindle wait` with no job id waits by default.
const defaultWakeWait = 30 * time.Minute

// wakePoll is how often a wake wait evaluates the run again.
var wakePoll = 5 * time.Second

// wakeArmed runs once a wake wait holds its lock and has its first view of
// the run. Tests replace it to know when a change will be seen.
var wakeArmed = func() {}

// wakeView is the view a wake wait compares. Tests replace it to inject a
// read error.
var wakeView = runView

// JobOptions returns what the engine gives the jobs commands: the run that
// the working directory drives, and the step check of `spindle run --step`.
func JobOptions() jobs.Options {
	return jobs.Options{RunRoot: runbind.Find, StepGuard: stepGuard}
}

// WaitCommand is `spindle wait [<job>...] [--timeout <duration>]`.
func WaitCommand() cli.Command {
	return cli.Command{Name: "wait", Summary: "wait for jobs, or for the run to change", Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		fs := flag.NewFlagSet("wait", flag.ContinueOnError)
		fs.SetOutput(stderr)
		timeoutArg := fs.String("timeout", "", "how long to wait (Go duration)")
		ids, err := parseInterspersed(fs, args)
		if err != nil {
			return 2
		}
		timeout := defaultWakeWait
		if len(ids) > 0 {
			timeout = defaultJobWait
		}
		if *timeoutArg != "" {
			d, err := time.ParseDuration(*timeoutArg)
			if err != nil || d <= 0 {
				fmt.Fprintf(stderr, "spindle wait: --timeout %q is not a positive duration\n", *timeoutArg)
				fmt.Fprintln(stderr, "usage: spindle wait [<job>...] [--timeout <duration>]")
				return 2
			}
			timeout = d
		}
		root, err := cwdRoot()
		if err != nil {
			fmt.Fprintf(stderr, "spindle wait: %v\n", err)
			return 1
		}
		if len(ids) > 0 {
			dirs, err := jobs.JobDirs(root)
			if err != nil {
				fmt.Fprintf(stderr, "spindle wait: %v\n", err)
				return 1
			}
			return jobs.WaitJobs(ctx, dirs, ids, timeout, stdout)
		}
		return wakeWait(ctx, root, timeout, stdout, stderr)
	}}
}

// wakeWait waits until the run has new work: a step id enters the ready or
// the human set, a job alive at the start of the wait ends, or the run
// finishes or stops being current. One wake wait runs per run; it holds
// <run dir>/wait.lock with its pid inside.
func wakeWait(ctx context.Context, root string, timeout time.Duration, stdout, stderr io.Writer) int {
	st, err := state.Active(root)
	if errors.Is(err, state.ErrNoRun) {
		noRunMessage(stderr, "wait")
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "spindle wait: %v\n", err)
		return 1
	}
	lock := filepath.Join(st.Dir, "wait.lock")
	unlock, ok, err := flock.TryLock(lock)
	if err != nil {
		fmt.Fprintf(stderr, "spindle wait: %v\n", err)
		return 1
	}
	if !ok {
		pid := "?"
		if p, _, ok := readWaitRecord(lock); ok {
			pid = p
		}
		fmt.Fprintf(stdout, "already waiting: pid %s; end the turn\n", pid)
		return 0
	}
	defer unlock()
	// The lock is a flock on the inode, so rewriting the content keeps it.
	if err := os.WriteFile(lock, []byte(waitRecord(os.Getpid())), 0o644); err != nil {
		fmt.Fprintf(stderr, "spindle wait: %v\n", err)
		return 1
	}

	base, done, err := wakeView(ctx, root, st)
	if err != nil {
		return wakeFail(stdout, stderr, err)
	}
	if done {
		fmt.Fprintln(stdout, "run spindle next")
		return 0
	}
	wakeArmed()
	limit := time.NewTimer(timeout)
	defer limit.Stop()
	for {
		poll := time.NewTimer(wakePoll)
		select {
		case <-poll.C:
		case <-limit.C:
			fmt.Fprintln(stdout, "no change; run spindle next")
			return 0
		case <-ctx.Done():
			poll.Stop()
			fmt.Fprintln(stdout, "no change; run spindle next")
			return 0
		}
		view, done, err := wakeView(ctx, root, st)
		if err != nil {
			return wakeFail(stdout, stderr, err)
		}
		if done || wakes(base, view) {
			fmt.Fprintln(stdout, "run spindle next")
			return 0
		}
	}
}

// waitRecord is the content a wake wait writes into wait.lock: its pid and
// the pid's start token (jobs.ProcStart), so a reused pid does not read as
// the wait. The record stays in the file after the wait ends.
func waitRecord(pid int) string {
	return strconv.Itoa(pid) + " " + jobs.ProcStart(pid) + "\n"
}

// readWaitRecord reads wait.lock: the pid and the start token after the
// first space (a ps start token holds spaces). A file written before the
// token was recorded holds the pid alone. ok is false when the file is
// missing or empty.
func readWaitRecord(path string) (pid, start string, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", false
	}
	pid, start, _ = strings.Cut(strings.TrimSpace(string(b)), " ")
	return pid, strings.TrimSpace(start), pid != ""
}

// waitArmed reports whether a wake wait runs for the run in runDir: the
// pid in its wait.lock runs with the recorded start token. It only reads
// the file; it never takes the lock, so a wait that starts at the same
// moment still gets it. A wait that crashed reads as not armed.
func waitArmed(runDir string) bool {
	p, start, ok := readWaitRecord(filepath.Join(runDir, "wait.lock"))
	if !ok {
		return false
	}
	pid, err := strconv.Atoi(p)
	if err != nil {
		return false
	}
	return jobs.PIDAlive(pid, start)
}

// wakeFail ends a wake wait whose view of the run failed. It still prints
// the wake line, so the stop-wake hook always wakes the controller, which
// then sees the error itself from spindle next.
func wakeFail(stdout, stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "spindle wait: %v\n", err)
	fmt.Fprintln(stdout, "run spindle next")
	return 1
}

// runSnapshot is what a wake wait watches, as sets compared by membership:
// the ready step ids, the human step ids (ready, or running in state) and
// the ids of the run's alive jobs.
type runSnapshot struct {
	ready, human, alive map[string]bool
}

// wakes reports whether cur holds new work against base, the snapshot at the
// start of the wait: a step id that entered the ready or the human set, or a
// job alive in base that is no longer alive. Ids that leave a set and jobs
// that start do not wake.
func wakes(base, cur runSnapshot) bool {
	for id := range cur.ready {
		if !base.ready[id] {
			return true
		}
	}
	for id := range cur.human {
		if !base.human[id] {
			return true
		}
	}
	for id := range base.alive {
		if !cur.alive[id] {
			return true
		}
	}
	return false
}

// runView takes the snapshot a wake wait compares. done is true when the run
// has finished or is no longer the current run. It reads only: Check takes
// no lock and writes nothing.
func runView(ctx context.Context, root string, st *state.Store) (runSnapshot, bool, error) {
	var snap runSnapshot
	cur, err := state.Active(root)
	if errors.Is(err, state.ErrNoRun) {
		return snap, true, nil
	}
	if err != nil {
		return snap, false, err
	}
	if cur.Dir != st.Dir {
		return snap, true, nil
	}
	d, err := Check(ctx, root, Options{})
	if errors.Is(err, state.ErrNoRun) {
		return snap, true, nil
	}
	if err != nil {
		return snap, false, err
	}
	if d.Done {
		return snap, true, nil
	}
	rs, err := st.Load()
	if err != nil {
		return snap, false, err
	}
	if rs.Finished != nil {
		return snap, true, nil
	}
	snap = runSnapshot{ready: map[string]bool{}, human: map[string]bool{}, alive: map[string]bool{}}
	for _, a := range d.Ready {
		snap.ready[a.Step.ID] = true
		if graph.IsHumanStep(a.Step.ID) {
			snap.human[a.Step.ID] = true
		}
	}
	for key, r := range rs.Steps {
		if !state.Archived(key) && graph.IsHumanStep(key) && r.State == state.StepRunning {
			snap.human[key] = true
		}
	}
	all, err := jobs.List(st.JobsDir())
	if err != nil {
		return runSnapshot{}, false, err
	}
	for _, j := range all {
		if jobs.Alive(j) {
			snap.alive[j.ID] = true
		}
	}
	return snap, false, nil
}

// stepGuard admits `spindle run --step <step>` only for a step the run
// expects now: a live running record, or a command step that Check lists
// as ready or that has an alive job.
func stepGuard(ctx context.Context, root, step string) error {
	noRun := errors.New("no active run; drop --step outside a run")
	st, err := state.Active(root)
	if errors.Is(err, state.ErrNoRun) {
		return noRun
	}
	if err != nil {
		return err
	}
	rs, err := st.Load()
	if err != nil {
		return err
	}
	if rs.Finished != nil {
		return noRun
	}
	if !state.Archived(step) {
		if r, ok := rs.Steps[step]; ok && r.State == state.StepRunning {
			return nil
		}
	}
	if isCommandStep(step) {
		alive, err := stepAliveJobs(st.JobsDir(), step)
		if err != nil {
			return err
		}
		if len(alive) > 0 {
			return nil
		}
		d, err := Check(ctx, root, Options{})
		if err != nil {
			return err
		}
		for _, a := range d.Ready {
			if a.Step.ID == step {
				return nil
			}
		}
	}
	running := runningSteps(rs)
	list := "none"
	if len(running) > 0 {
		list = strings.Join(running, ", ")
	}
	return fmt.Errorf("step %s is not running; running steps: %s; copy the run line from your brief", step, list)
}
