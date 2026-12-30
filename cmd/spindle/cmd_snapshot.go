package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
)

func init() {
	cli.Register(gitx.SnapshotCommand())
}
