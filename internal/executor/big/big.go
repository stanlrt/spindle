// Package big gives a whole task to one session of a strong model. The session
// plans, delegates and reviews as it likes.
package big

import (
	_ "embed"
	"fmt"
	"path"
	"strings"
	"text/template"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
)

// Executor holds what the profile and the harness decide.
type Executor struct {
	Model      string // empty: the harness's default
	Permission string
	// CommandLimit is the time after which the harness stops a command in the
	// background. 0 means that no limit is known.
	CommandLimit time.Duration
}

var _ executor.Executor = Executor{}

//go:embed prompt.tmpl
var promptText string

var prompt = template.Must(template.New("prompt").Option("missingkey=error").Parse(promptText))

// ReportFile is where the prompt tells the agent to write its report. Git
// ignores the folder, so the worktree stays clean.
const ReportFile = ".spindle/report.toml"

// Prepare implements executor.Executor.
func (e Executor) Prepare(a executor.Assignment) (session.Launch, error) {
	if a.Task.Stub {
		return session.Launch{}, fmt.Errorf("task %s has no spec.md; write it with the user first", a.Task.ID)
	}
	if e.CommandLimit < 0 {
		return session.Launch{}, fmt.Errorf("the command limit %v of the harness is negative", e.CommandLimit)
	}
	report, err := reportForm(a.Task)
	if err != nil {
		return session.Launch{}, err
	}
	var text strings.Builder
	if err := prompt.Execute(&text, map[string]any{
		"A":             a,
		"HasPartInputs": hasPartInputs(a.Inputs),
		"TaskFile":      path.Join(a.TaskDir, "task.toml"),
		"SpecFile":      path.Join(a.TaskDir, "spec.md"),
		"ReportFile":    ReportFile,
		"Report":        report,
		"CommandLimit":  inWords(e.CommandLimit),
	}); err != nil {
		return session.Launch{}, fmt.Errorf("prompt of task %s: %w", a.Task.ID, err)
	}
	return session.Launch{
		Name:       fmt.Sprintf("%s-%d", a.Task.ID, a.Attempt),
		Dir:        a.Worktree,
		Prompt:     text.String(),
		Model:      e.Model,
		Permission: e.Permission,
	}, nil
}

func hasPartInputs(inputs []executor.Input) bool {
	for _, in := range inputs {
		if len(in.Files) > 0 || strings.Contains(in.Task, "/") {
			return true
		}
	}
	return false
}

// MayFinish implements executor.Executor. The session has no steps that could
// be open, and its own review is no proof.
func (Executor) MayFinish(executor.Assignment) error { return nil }

// inWords is a time as the prompt says it, or empty for 0. It rounds nothing:
// an agent plans its commands by it.
func inWords(d time.Duration) string {
	count, unit := d/time.Minute, "minute"
	switch {
	case d == 0:
		return ""
	case d%time.Second != 0:
		return d.String()
	case d%time.Minute != 0:
		count, unit = d/time.Second, "second"
	}
	if count != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", count, unit)
}

// reportForm is an empty report on the task, with every rule filled in.
func reportForm(t task.Task) (string, error) {
	type evidence struct {
		Rule  string `toml:"rule"`
		Proof string `toml:"proof"`
	}
	form := struct {
		Summary   string     `toml:"summary"`
		Interface string     `toml:"interface"`
		NotDone   string     `toml:"not_done"`
		Evidence  []evidence `toml:"evidence"`
	}{}
	for _, a := range t.Accept {
		form.Evidence = append(form.Evidence, evidence{Rule: a.Rule})
	}
	data, err := toml.Marshal(form)
	if err != nil {
		return "", fmt.Errorf("report form of task %s: %w", t.ID, err)
	}
	return strings.TrimSpace(string(data)), nil
}
