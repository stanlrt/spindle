package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/stanlrt/spindle/internal/cli"
	agyplugins "github.com/stanlrt/spindle/internal/harness/agy"
	"github.com/stanlrt/spindle/internal/initcmd"
	"github.com/stanlrt/spindle/internal/install"
	"github.com/stanlrt/spindle/internal/statusline"
)

func init() {
	cli.Register(initcmd.InitCommand(runInitUserSetup))
}

func runInitUserSetup(ctx context.Context, repoRoot string, dryRun, yes bool, stdout, stderr io.Writer) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("user setup: %w", err)
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return fmt.Errorf("user setup: %w", err)
	}
	embedded, err := statusline.StatuslineEmbedded()
	if err != nil {
		return fmt.Errorf("user setup: %w", err)
	}
	env := install.Env{
		Getenv:             os.Getenv,
		Home:               home,
		Exe:                exe,
		RepoRoot:           repoRoot,
		StatuslineEmbedded: embedded,
		In:                 os.Stdin,
		Out:                stdout,
		Claude:             claudeRunner(ctx, stdout, stderr),
		Agy:                agyplugins.DefaultRunner(nil),
		LookPath:           exec.LookPath,
	}
	if fi, err := os.Stdin.Stat(); err == nil {
		env.TTY = fi.Mode()&os.ModeCharDevice != 0
	}
	return install.Run(env, install.Options{DryRun: dryRun, Yes: yes})
}
