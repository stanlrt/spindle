package main

import (
	"github.com/stanlrt/spindle/internal/batches"
	"github.com/stanlrt/spindle/internal/cli"
)

func init() {
	cli.Register(batches.BatchesCommand())
}
