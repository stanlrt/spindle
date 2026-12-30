package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/statusline"
	"github.com/stanlrt/spindle/internal/taskcli"
)

func init() {
	cli.Register(statusline.StatuslineCommand(claudecode.SessionDir, taskcli.StatuslineSegment))
}
