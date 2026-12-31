//go:build !unix

package dispatch

import (
	"context"
	"os"
	"os/exec"
)

// shell is the command line that runs a command of .spindle.toml.
func shell(command string) []string { return []string{"cmd", "/C", command} }

// runChild runs a command and ends it with ctx. This system passes no lock on to
// a child. So a command that outlived this process is not found again, and runs
// beside its repetition until it ends.
func runChild(ctx context.Context, _, dir string, out *os.File, args []string, started func(group int)) error {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, out, out
	if err := cmd.Start(); err != nil {
		return err
	}
	started(cmd.Process.Pid)
	err := cmd.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

func endChild(context.Context, string) error { return nil }
