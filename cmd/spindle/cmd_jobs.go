package main

import (
	"github.com/stanlrt/spindle/internal/cli"
)

func init() {
	cli.Register(jobOptions.JobsCommand())
	cli.Register(jobOptions.StopCommand())
	cli.Register(jobOptions.LogsCommand())
}
