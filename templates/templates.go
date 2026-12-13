// Package templates holds the agent prompt templates that spindle hands out
// through `spindle template <name>`. Each template is a Markdown file beside
// this one; the dispatch prompt names the template to read.
package templates

import (
	"context"
	"embed"
	"fmt"
	"io"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
)

//go:embed *.md
var files embed.FS

// Names lists every template the engine names in `template:` lines, plus question.
var Names = []string{"implementer", "fixer", "plan-reviewer", "task-reviewer",
	"final-reviewer", "refactor-reviewer", "plan-consultant", "question"}

// Get returns the text of <name>.md. A name not in Names is an error.
func Get(name string) (string, error) {
	for _, n := range Names {
		if n == name {
			b, err := files.ReadFile(name + ".md")
			if err != nil {
				return "", err
			}
			return string(b), nil
		}
	}
	return "", fmt.Errorf("unknown template %q (known: %s)", name, strings.Join(Names, ", "))
}

// TemplateCommand is `spindle template [<name>]`: no name lists Names, one
// per line; a known name prints its text; an unknown name prints Get's error
// and exits 1; more than one argument prints usage and exits 2.
func TemplateCommand() cli.Command {
	return cli.Command{
		Name:    "template",
		Summary: "print an agent prompt template, or list them",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			switch len(args) {
			case 0:
				for _, n := range Names {
					fmt.Fprintln(stdout, n)
				}
				return 0
			case 1:
				text, err := Get(args[0])
				if err != nil {
					fmt.Fprintf(stderr, "spindle: %v\n", err)
					return 1
				}
				io.WriteString(stdout, text)
				return 0
			default:
				fmt.Fprintln(stderr, "usage: spindle template [<name>]")
				return 2
			}
		},
	}
}
