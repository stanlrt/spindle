package jobs

import (
	"context"
	"os/exec"
	"time"
)

// Options is what the job layer needs from its caller. The zero value runs
// jobs without admission, idle watch or step check, in the repository of the
// working directory.
//
// Stop and KillTagged take no Options, so no caller can weaken their guard by
// leaving a field out.
type Options struct {
	// OwnerEnv names the variables that hold the pid of the harness process
	// that owns the jobs started under it. See Owner.
	OwnerEnv []string

	// SupervisorCommand builds the detached supervisor process for job id.
	// Nil re-executes this binary with the hidden __supervise command; only
	// tests set it.
	SupervisorCommand func(jobsDir, id string) (*exec.Cmd, error)

	// Admit, when non-nil, gates a job's child. The supervisor marks the job
	// queued, calls Admit with the supervisor's context (cancelled by SIGINT or
	// SIGTERM), and starts the child only after Admit returns nil. An error ends
	// the job with exit code 125, except that a job marked Stopped, or an error
	// after the context ended, ends as stopped with exit code 143. Queue time does
	// not count toward the deadline.
	Admit func(ctx context.Context, j *Job) error

	// OnExit, when non-nil, is called by the supervisor after the job's exit,
	// usage and ExitCode are recorded, and only when the child ran (PID > 0): a
	// job that was denied, stopped while queued, or failed to start has no cost to
	// record. A panic in it is recovered, and a call that
	// runs longer than hookWait is abandoned, so it never blocks recording.
	OnExit func(j *Job)

	// IdleAfter, when non-nil, gives the quiet time after which the supervisor
	// marks job j idle. It is called when the child has started and, for a
	// job with exclusive names, before it takes the locks; nil, a
	// non-positive result or a panic means the job is not watched.
	IdleAfter func(j *Job) time.Duration

	// OnIdle, when non-nil, is called with a copy of the job record after its
	// Idle field is set or cleared: on every sample while Idle is set, and once
	// when it is cleared (Idle nil). A panic in it is recovered. At most one
	// call per job runs at a time: a sample skips its call while the last one
	// still runs, and the clear call waits for it (up to hookWait, then runs
	// after it), so a "set" call never ends after the clear.
	OnIdle func(j *Job)

	// RunRoot finds the root of the run bound to the working directory cwd; ok
	// is false when none is bound. The jobs commands use the found root, so a
	// run line typed in another checkout reaches the run's worktree. Nil finds
	// none.
	RunRoot func(cwd string) (root string, ok bool, err error)

	// StepGuard checks a step id before `spindle run --step` starts a job. An
	// error refuses the job. Nil checks nothing.
	StepGuard func(ctx context.Context, root, step string) error

	// UserMinFreeDiskMB returns machine.min_free_disk_mb from the user config
	// file, whether the file sets it, and the path of that file. Nil applies
	// DefaultMinFreeDiskMB.
	UserMinFreeDiskMB func() (mb int, set bool, path string, err error)

	// SharedHelpers is the helper table that SweepTagged and Unspared read.
	// Entries only spare, never select.
	SharedHelpers []SharedHelper
}
