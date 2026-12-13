package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/status"
)

func init() {
	cli.Register(status.StatusCommand())
}
