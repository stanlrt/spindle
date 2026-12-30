package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/engine"
)

func init() {
	cli.Register(engine.CheckAskCommand())
}
