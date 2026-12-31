package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/big"
	"github.com/stanlrt/spindle/internal/executor/small"
	"github.com/stanlrt/spindle/internal/gitx"
	agyplugins "github.com/stanlrt/spindle/internal/harness/agy"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/runbind"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/agy"
	"github.com/stanlrt/spindle/internal/session/claude"
	"github.com/stanlrt/spindle/internal/session/codex"
	"github.com/stanlrt/spindle/internal/status"
	"github.com/stanlrt/spindle/internal/taskcli"
	"github.com/stanlrt/spindle/internal/trunk"
)

// taskOptions is what this binary offers to the task graph. Tests replace its
// harnesses and publisher with fakes via SPINDLE_TEST_FAKES.
var taskOptions = dispatch.Options{
	Harnesses: map[string]session.Harness{
		agy.Name:    agy.New(),
		claude.Name: claude.New(),
		codex.Name:  codex.New(),
	},
	Executors: map[string]func(dispatch.Profile) executor.Executor{
		"big": func(p dispatch.Profile) executor.Executor {
			return big.Executor{Model: p.Model, Permission: p.Permission}
		},
		"small": func(p dispatch.Profile) executor.Executor {
			return small.New(small.Options{
				Profile:         p.Name,
				Model:           p.Model,
				Permission:      p.Permission,
				ReviewerProfile: p.Reviewer,
			})
		},
	},
	Publisher: func(ctx context.Context, t *trunk.Trunk) (land.Publisher, error) {
		server, err := land.NewGitHub(ctx, t)
		if errors.As(err, new(*trunk.SetupError)) {
			// Non-GitHub / local scratch remote: let Backend (land.BatchBackend) handle landing.
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return land.PullRequests{Trunk: t, Server: server}, nil
	},
	Backend: func(_ context.Context, t *trunk.Trunk) (land.Backend, error) {
		return &land.BatchBackend{Trunk: t}, nil
	},
	Limits: dispatch.DefaultLimits(),
	Now:    time.Now,
}

func init() {
	for _, c := range taskcli.Commands(
		func() dispatch.Options { return taskOptions },
		taskcli.WithDisableLegacyPlugins(disableClaudeLegacyPlugins),
		taskcli.WithDisableAgyLegacyPlugins(disableAgyLegacyPlugins),
		taskcli.WithActiveRun(hasActiveRunAt),
	) {
		cli.Register(c)
	}
}

func hasActiveRunAt(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	dirCommon := gitCommonDir(dir)
	if dirCommon == "" {
		return false
	}
	if root, ok, _ := runbind.Find(dir); ok && sameGitRepo(dirCommon, root) {
		return true
	}
	root, found := status.FindRoot(dir)
	if !found || !sameGitRepo(dirCommon, root) {
		return false
	}
	snap, err := status.Read(root)
	return err == nil && snap != nil && snap.Active
}

func gitCommonDir(dir string) string {
	repo, err := gitx.Open(dir)
	if err != nil {
		return ""
	}
	common, err := repo.Git(context.Background(), "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || strings.TrimSpace(common) == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(common); err == nil {
		return real
	}
	return filepath.Clean(common)
}

func sameGitRepo(dirCommon, root string) bool {
	if dirCommon == "" || strings.TrimSpace(root) == "" {
		return false
	}
	rootCommon := gitCommonDir(root)
	return rootCommon != "" && rootCommon == dirCommon
}

func disableClaudeLegacyPlugins(repoRoot string) ([]string, error) {
	home, _ := os.UserHomeDir()
	userSettings := claudecode.SettingsPath(os.Getenv, home)
	if !filepath.IsAbs(userSettings) {
		userSettings = ""
	}
	return claudecode.DisableLegacyPluginsForRepo(repoRoot, userSettings)
}

func disableAgyLegacyPlugins() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil, nil
	}
	if !agyplugins.HasSuperpowersPluginDir(home) {
		return nil, nil
	}
	run := agyplugins.DefaultRunner(nil)
	if run == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return agyplugins.DisableLegacyPlugins(ctx, run)
}
