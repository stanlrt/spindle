package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/jobs"
)

func init() {
	cli.Register(jobs.JobsCommand())
	cli.Register(jobs.StopCommand())
	cli.Register(jobs.LogsCommand())
}
