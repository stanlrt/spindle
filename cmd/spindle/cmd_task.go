package main

import (
	"context"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/big"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/taskcli"
	"github.com/stanlrt/spindle/internal/trunk"
)

// taskOptions is what this binary offers to the task graph. It has no harness
// yet, so serve refuses to start. Tests put their own in.
var taskOptions = dispatch.Options{
	Executors: map[string]func(dispatch.Profile) executor.Executor{
		"big": func(p dispatch.Profile) executor.Executor {
			return big.Executor{Model: p.Model, Permission: p.Permission}
		},
	},
	Publisher: func(ctx context.Context, t *trunk.Trunk) (land.Publisher, error) {
		server, err := land.NewGitHub(ctx, t)
		return land.PullRequests{Trunk: t, Server: server}, err
	},
	Limits: dispatch.DefaultLimits(),
	Now:    time.Now,
}

func init() {
	for _, c := range taskcli.Commands(func() dispatch.Options { return taskOptions }) {
		cli.Register(c)
	}
}
