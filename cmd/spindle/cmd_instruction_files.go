package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/review"
)

func init() {
	cli.Register(review.InstructionFilesCommand(reviewSettings))
}
