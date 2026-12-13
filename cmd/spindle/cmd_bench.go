package main

import (
	"github.com/stanlrt/spindle/internal/bench"
	"github.com/stanlrt/spindle/internal/cli"
)

func init() {
	cli.Register(bench.BenchCommand())
}
