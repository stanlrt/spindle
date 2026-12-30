package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/state"
)

func init() {
	cli.Register(state.LedgerCommand())
}
