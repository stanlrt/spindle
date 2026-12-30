package main

import (
	"github.com/stanlrt/spindle/internal/cli"
)

func init() {
	cli.Register(jobOptions.RunCommand())
	cli.Register(jobOptions.SuperviseCommand())
}
