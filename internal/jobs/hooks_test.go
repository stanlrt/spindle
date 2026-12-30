package jobs

import (
	"context"
	"io"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/gitx"
)

// The behaviour tests of this package were written when the fields of Options
// were package variables. These variables and functions keep their names, so
// the tests still set a hook for one test and read as they did.
var (
	Admit             func(ctx context.Context, j *Job) error
	OnExit            func(j *Job)
	IdleAfter         func(j *Job) time.Duration
	OnIdle            func(j *Job)
	SupervisorCommand = defaultSupervisorCommand

	ownerVars     []string
	sharedHelpers []SharedHelper
	runRoot       func(cwd string) (string, bool, error)
	stepGuard     func(ctx context.Context, root, step string) error
)

func testOptions() *Options {
	return &Options{
		OwnerEnv:          ownerVars,
		SupervisorCommand: SupervisorCommand,
		Admit:             Admit,
		OnExit:            OnExit,
		IdleAfter:         IdleAfter,
		OnIdle:            OnIdle,
		RunRoot:           runRoot,
		StepGuard:         stepGuard,
		UserMinFreeDiskMB: config.UserMinFreeDiskMB,
		SharedHelpers:     sharedHelpers,
	}
}

func RegisterOwnerEnv(name string) { ownerVars = []string{name} }

func SetSharedHelpers(list []SharedHelper) { sharedHelpers = list }

func RegisterRunRoot(f func(cwd string) (string, bool, error)) { runRoot = f }

func RegisterStepGuard(g func(ctx context.Context, root, step string) error) { stepGuard = g }

func Owner() (int, string) { return testOptions().Owner() }

func Start(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration) (*Job, error) {
	return testOptions().Start(jobsDir, run, step, argv, dir, tree, deadline)
}

func StartExclusive(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, names []string) (*Job, error) {
	return testOptions().StartExclusive(jobsDir, run, step, argv, dir, tree, deadline, names)
}

func Supervise(ctx context.Context, jobsDir, id string) int {
	return testOptions().Supervise(ctx, jobsDir, id)
}

func SweepTagged(jobsDir, run string, steps map[string]StepEnd, runFinished bool, spare []Spare) (map[string]int, error) {
	return testOptions().SweepTagged(jobsDir, run, steps, runFinished, spare)
}

func Unspared(procs []TagProc, spare []Spare) []TagProc { return testOptions().Unspared(procs, spare) }

func helperOf(p TagProc) *SharedHelper { return testOptions().helperOf(p) }

func RunCommand() cli.Command { return testOptions().RunCommand() }

func JobsCommand() cli.Command { return testOptions().JobsCommand() }

func LogsCommand() cli.Command { return testOptions().LogsCommand() }

func StopCommand() cli.Command { return testOptions().StopCommand() }

func DiskFloor() (int, string, error) { return testOptions().DiskFloor() }

func diskGate(dir string) (refuse, warn string) { return testOptions().diskGate(dir) }

func openHere() (*gitx.Repo, string, error) { return testOptions().openHere() }

func runMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return testOptions().runMain(ctx, args, stdout, stderr)
}

func jobsMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return testOptions().jobsMain(ctx, args, stdout, stderr)
}

func stopMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return testOptions().stopMain(ctx, args, stdout, stderr)
}

func logsMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return testOptions().logsMain(ctx, args, stdout, stderr)
}
