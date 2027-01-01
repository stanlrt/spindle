package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/taskcli"
)

func init() {
	cli.Register(taskcli.Status(func() dispatch.Options { return taskOptions }))
}
