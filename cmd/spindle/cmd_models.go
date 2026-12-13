package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
)

func init() {
	cli.Register(config.ModelsCommand())
}
