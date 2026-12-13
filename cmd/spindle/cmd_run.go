package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/jobs"
)

func init() {
	cli.Register(jobs.RunCommand())
	cli.Register(jobs.SuperviseCommand())
}
