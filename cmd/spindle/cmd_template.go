package main

import (
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/templates"
)

func init() {
	cli.Register(templates.TemplateCommand())
}
