package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/shellcheck"
)

func init() { cli.Register(shellcheck.CheckShellCommand()) }
