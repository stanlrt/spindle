package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
)

// WriteText prints a decision: one block per ready step, else WAIT or DONE.
func WriteText(w io.Writer, d graph.Decision) {
	if d.Done {
		fmt.Fprintln(w, "DONE")
		return
	}
	for i, a := range d.Ready {
		if i > 0 {
			fmt.Fprintln(w)
		}
		writeStep(w, a.Step)
	}
	if len(d.Ready) == 0 && len(d.Waiting) > 0 {
		fmt.Fprintln(w, "WAIT")
		for _, l := range d.Waiting {
			fmt.Fprintln(w, l)
		}
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func writeStep(w io.Writer, s model.Step) {
	line := func(k, v string) { fmt.Fprintf(w, "%s: %s\n", k, v) }
	fmt.Fprintf(w, "STEP %s\n", s.ID)
	line("kind", string(s.Kind))
	if s.Role != "" {
		line("role", string(s.Role))
	}
	if s.Kind == model.StepKindAgent {
		line("model", s.Model)
		if s.Effort != "" {
			line("effort", s.Effort)
		}
		line("advisor", fmt.Sprint(s.Advisor))
		resume := s.Resume
		if resume == "" {
			resume = "-"
		}
		line("resume", resume)
		if s.Template != "" {
			line("template", s.Template)
		}
		line("brief", s.Brief)
		if s.Report != "" {
			line("report", s.Report)
		}
	}
	if s.Run != "" {
		line("run", s.Run)
	}
	if s.Workers > 0 {
		line("workers", fmt.Sprint(s.Workers))
	}
	if s.Reason != "" {
		line("reason", oneLine(s.Reason))
	}
	if !s.Deadline.IsZero() {
		line("deadline", s.Deadline.UTC().Format(time.RFC3339))
	}
	switch {
	case s.Kind == model.StepKindCommand:
		line("done", "automatic: the engine records the result when the job ends")
	case s.Kind == model.StepKindAgent && s.Role != model.RoleController:
		line("done", fmt.Sprintf("spindle done %s --agent-id <id> --input-tokens <n> --output-tokens <n>", s.ID))
	case s.Kind == model.StepKindHuman:
		line("done", fmt.Sprintf("spindle done %s answered --file <answer.md>", s.ID))
	case s.Kind != model.StepKindAuto:
		line("done", fmt.Sprintf("spindle done %s <status>", s.ID))
	}
	if len(s.Statuses) > 0 {
		line("statuses", statusList(s.Statuses))
	}
}

type jsonOut struct {
	Ready   []model.Step `json:"ready"`
	Waiting []string     `json:"waiting"`
	Done    bool         `json:"done"`
}

// WriteJSON prints a decision as JSON.
func WriteJSON(w io.Writer, d graph.Decision) {
	out := jsonOut{Ready: []model.Step{}, Waiting: d.Waiting, Done: d.Done}
	if out.Waiting == nil {
		out.Waiting = []string{}
	}
	for _, a := range d.Ready {
		out.Ready = append(out.Ready, a.Step)
	}
	b, _ := json.Marshal(out)
	fmt.Fprintln(w, string(b))
}
