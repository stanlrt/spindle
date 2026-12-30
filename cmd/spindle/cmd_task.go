package main

import (
	"context"
	"errors"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/big"
	"github.com/stanlrt/spindle/internal/executor/small"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/agy"
	"github.com/stanlrt/spindle/internal/session/claude"
	"github.com/stanlrt/spindle/internal/session/codex"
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
			// Non-GitHub / local scratch remote: let Backend (land.Direct) handle landing.
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return land.PullRequests{Trunk: t, Server: server}, nil
	},
	Backend: func(_ context.Context, t *trunk.Trunk) (land.Backend, error) {
		return land.Direct{Trunk: t}, nil
	},
	Limits: dispatch.DefaultLimits(),
	Now:    time.Now,
}

func init() {
	for _, c := range taskcli.Commands(func() dispatch.Options { return taskOptions }) {
		cli.Register(c)
	}
}
