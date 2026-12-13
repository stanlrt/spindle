package main

import (
	"context"
	"io"
	"os/exec"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/install"
)

func init() {
	cli.Register(install.InstallCommand(claudeRunner))
}

func claudeRunner(ctx context.Context, stdout, stderr io.Writer) func(args ...string) error {
	path, err := exec.LookPath(claudecode.CLI)
	if err != nil {
		return nil
	}
	return func(args ...string) error {
		c := exec.CommandContext(ctx, path, args...)
		c.Stdout, c.Stderr = stdout, stderr
		return c.Run()
	}
}
