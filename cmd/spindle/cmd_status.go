package main

import (
	"os"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/status"
	"github.com/stanlrt/spindle/internal/taskcli"
)

func init() {
	cli.Register(taskcli.Status(func() dispatch.Options { return taskOptions }, status.StatusCommand(), runActive))
}

// runActive reports whether a run of the old engine is active here.
func runActive() bool {
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	root, found := status.FindRoot(cwd)
	if !found {
		return false
	}
	snap, err := status.Read(root)
	return err != nil || snap != nil && snap.Active // status tells the error
}
