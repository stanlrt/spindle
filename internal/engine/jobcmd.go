package engine

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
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

func init() {
	jobs.RegisterStepGuard(stepGuard)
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
			dirs, err := waitJobDirs(root)
			if err != nil {
				fmt.Fprintf(stderr, "spindle wait: %v\n", err)
				return 1
			}
			return jobs.WaitJobs(ctx, dirs, ids, timeout, stdout)
		}
		return wakeWait(ctx, root, timeout, stdout, stderr)
	}}
}

// waitJobDirs lists the job directories `spindle run` uses: the current
// run's jobs directory first, when a run is current, then the scratch one.
func waitJobDirs(root string) ([]string, error) {
	scratch, err := workspace.Scratch(root)
	if err != nil {
		return nil, err
	}
	dirs := []string{filepath.Join(scratch, "jobs")}
	run, ok, err := workspace.CurrentRunDir(root)
	if err != nil {
		return nil, err
	}
	if ok {
		dirs = append([]string{filepath.Join(run, "jobs")}, dirs...)
	}
	return dirs, nil
}

// wakeWait waits until the run changes: its ready ids, its human ids or its
// ledger length, or it finishes. One wake wait runs per run; it holds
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
		if b, err := os.ReadFile(lock); err == nil && strings.TrimSpace(string(b)) != "" {
			pid = strings.TrimSpace(string(b))
		}
		fmt.Fprintf(stdout, "already waiting: pid %s; end the turn\n", pid)
		return 0
	}
	defer unlock()
	// The lock is a flock on the inode, so rewriting the content keeps it.
	if err := os.WriteFile(lock, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		fmt.Fprintf(stderr, "spindle wait: %v\n", err)
		return 1
	}

	base, done, err := runView(ctx, root, st)
	if err != nil {
		fmt.Fprintf(stderr, "spindle wait: %v\n", err)
		return 1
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
		view, done, err := runView(ctx, root, st)
		if err != nil {
			fmt.Fprintf(stderr, "spindle wait: %v\n", err)
			return 1
		}
		if done || view != base {
			fmt.Fprintln(stdout, "run spindle next")
			return 0
		}
	}
}

// runView summarizes what a wake wait watches: the ready ids, the human ids
// (ready, or running in state) and the ledger length. done is true when the
// run has finished or is no longer the current run. It reads only: Check
// takes no lock and writes nothing.
func runView(ctx context.Context, root string, st *state.Store) (string, bool, error) {
	cur, err := state.Active(root)
	if errors.Is(err, state.ErrNoRun) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	if cur.Dir != st.Dir {
		return "", true, nil
	}
	d, err := Check(ctx, root, Options{})
	if errors.Is(err, state.ErrNoRun) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	if d.Done {
		return "", true, nil
	}
	rs, err := st.Load()
	if err != nil {
		return "", false, err
	}
	if rs.Finished != nil {
		return "", true, nil
	}
	var ready []string
	human := map[string]bool{}
	for _, a := range d.Ready {
		ready = append(ready, a.Step.ID)
		if strings.HasPrefix(a.Step.ID, "human/") {
			human[a.Step.ID] = true
		}
	}
	for key, r := range rs.Steps {
		if !state.Archived(key) && strings.HasPrefix(key, "human/") && r.State == state.StepRunning {
			human[key] = true
		}
	}
	evs, _, err := st.ReadLedgerTorn()
	if err != nil {
		return "", false, err
	}
	slices.Sort(ready)
	humans := make([]string, 0, len(human))
	for id := range human {
		humans = append(humans, id)
	}
	slices.Sort(humans)
	return fmt.Sprintf("ready %s; human %s; ledger %d", strings.Join(ready, " "), strings.Join(humans, " "), len(evs)), false, nil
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
		all, err := jobs.List(st.JobsDir())
		if err != nil {
			return err
		}
		for _, j := range all {
			if j.Step == step && jobs.Alive(j) {
				return nil
			}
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
	var running []string
	for key, r := range rs.Steps {
		if !state.Archived(key) && r.State == state.StepRunning {
			running = append(running, key)
		}
	}
	slices.Sort(running)
	list := "none"
	if len(running) > 0 {
		list = strings.Join(running, ", ")
	}
	return fmt.Errorf("step %s is not running; running steps: %s; copy the run line from your brief", step, list)
}
