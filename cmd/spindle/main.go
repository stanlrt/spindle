// Command spindle is the workflow engine's command-line entry point.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/jobs"
)

func main() {
	// Before anything starts a process: a descriptor inherited from the caller
	// (a held lock file) must not reach the supervisor, a job or a git child.
	jobs.MarkCloseOnExec()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Main(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
