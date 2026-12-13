package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/statusline"
)

func init() { cli.Register(statusline.StatuslineCommand(claudecode.SessionDir)) }
