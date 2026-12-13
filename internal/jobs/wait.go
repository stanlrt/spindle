package jobs

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
)

// waitPoll is how often WaitJobs rereads the job records.
var waitPoll = time.Second

// WaitJobs waits until every job in ids has ended, searching dirs in order for
// each record, and writes the outcome to w. When all have ended it prints one
// line per job in argument order, `<id> exit <code> log <path>`, or
// `<id> <state> log <path>` for a job that ended with no exit code of its own
// (stopped, lost), and returns the first non-zero exit code in argument order,
// else 0; a job with no exit code counts as exit 1. An unknown id prints
// `spindle wait: unknown job <id>` and returns 2 at once. When timeout passes
// first, or ctx ends, it prints the ids still running and returns 124. A
// timeout of zero or less waits with no limit.
func WaitJobs(ctx context.Context, dirs []string, ids []string, timeout time.Duration, w io.Writer) int {
	var limit <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		limit = t.C
	}
	for {
		jobs := make([]Job, len(ids))
		var running []string
		for i, id := range ids {
			j, ok, err := lookupJob(dirs, id)
			if err != nil {
				fmt.Fprintf(w, "spindle wait: %v\n", err)
				return 2
			}
			if !ok {
				fmt.Fprintf(w, "spindle wait: unknown job %s\n", id)
				return 2
			}
			j, ended, err := settle(dirs, j)
			if err != nil {
				fmt.Fprintf(w, "spindle wait: %v\n", err)
				return 2
			}
			jobs[i] = j
			if !ended {
				running = append(running, id)
			}
		}
		if len(running) == 0 {
			return printEnded(jobs, w)
		}
		poll := time.NewTimer(waitPoll)
		select {
		case <-poll.C:
			continue
		case <-limit:
		case <-ctx.Done():
		}
		poll.Stop()
		fmt.Fprintf(w, "still running; run spindle wait again: %s\n", strings.Join(running, " "))
		return 124
	}
}

// lookupJob reads the record of job id from the first of dirs that holds it.
// An id that is not a valid job id is unknown, like one no dir holds.
func lookupJob(dirs []string, id string) (Job, bool, error) {
	if !validID(id) {
		return Job{}, false, nil
	}
	_, j, ok, err := searchJob(dirs, id)
	return j, ok, err
}

// settle reports whether job j, a record read moments ago, has ended, and
// returns the record to judge it by. A record with Ended has ended. One with
// no live process is reread first: the supervisor writes the end record and
// then exits, so a job that ended after the first read has its exit code in
// the fresh copy. Only a fresh record that still has no Ended is lost.
func settle(dirs []string, j Job) (Job, bool, error) {
	if j.Ended != nil {
		return j, true, nil
	}
	if Alive(j) {
		return j, false, nil
	}
	fresh, ok, err := lookupJob(dirs, j.ID)
	if err != nil {
		return j, false, err
	}
	if !ok {
		return j, true, nil
	}
	// A record read before StartExclusive wrote the supervisor's pid is a
	// live job, not an ended one.
	if fresh.Ended == nil && Alive(fresh) {
		return fresh, false, nil
	}
	return fresh, true, nil
}

// printEnded writes one line per ended job and returns the first non-zero
// exit code in argument order, else 0.
func printEnded(jobs []Job, w io.Writer) int {
	now := time.Now()
	code := 0
	for _, j := range jobs {
		c := 1
		if j.Ended != nil && !j.Stopped && j.ExitCode != nil {
			c = *j.ExitCode
			fmt.Fprintf(w, "%s exit %d log %s\n", j.ID, c, j.Log)
		} else {
			fmt.Fprintf(w, "%s %s log %s\n", j.ID, State(j, now), j.Log)
		}
		if code == 0 && c != 0 {
			code = c
		}
	}
	return code
}

// StepGuard checks a step id before `spindle run --step` starts a job. A
// non-nil error refuses the job.
type StepGuard func(ctx context.Context, root, step string) error

var (
	stepGuardMu sync.Mutex
	stepGuard   StepGuard
)

// RegisterStepGuard stores g as the process-wide step guard, replacing any
// earlier one. A nil g removes the check.
func RegisterStepGuard(g StepGuard) {
	stepGuardMu.Lock()
	defer stepGuardMu.Unlock()
	stepGuard = g
}

// checkStep runs the registered step guard, if any.
func checkStep(ctx context.Context, root, step string) error {
	stepGuardMu.Lock()
	g := stepGuard
	stepGuardMu.Unlock()
	if g == nil {
		return nil
	}
	return g(ctx, root, step)
}

// liveDuplicate returns the alive job in dir with the same step, argv and
// tree, if one exists.
func liveDuplicate(dir, step string, argv []string, tree string) (Job, bool, error) {
	js, err := List(dir)
	if err != nil {
		return Job{}, false, err
	}
	for _, j := range js {
		if j.Step == step && j.Tree == tree && slices.Equal(j.Argv, argv) && Alive(j) {
			return j, true, nil
		}
	}
	return Job{}, false, nil
}
