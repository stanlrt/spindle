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

// NextFormat tunes the harness-specific lines WriteNext prints.
type NextFormat struct {
	// AgentType is the subagent type printed for non-controller agent steps;
	// empty prints no agent-type line.
	AgentType string
	// AgentDoneFlags follow the step id on a non-controller agent's done line.
	AgentDoneFlags string
	// Wake tells the controller how to wait after a WAIT section.
	Wake string
}

func (f NextFormat) withDefaults() NextFormat {
	if f.AgentDoneFlags == "" {
		f.AgentDoneFlags = "--agent-id <id> --tokens <n>"
	}
	if f.Wake == "" {
		f.Wake = "start spindle wait in the background, then end the turn"
	}
	return f
}

// WriteNext prints a decision for the controller: one block per ready step
// with the prompt to pass verbatim, then HELD, then WAIT with its wake line.
// After any steps the last line names every printed id.
func WriteNext(w io.Writer, d graph.Decision, f NextFormat) {
	f = f.withDefaults()
	if d.Done {
		fmt.Fprintln(w, "DONE")
		return
	}
	sections := 0
	section := func() {
		if sections > 0 {
			fmt.Fprintln(w)
		}
		sections++
	}
	var printed []string
	for _, a := range d.Ready {
		section()
		writeNextStep(w, a.Step, f)
		printed = append(printed, a.Step.ID)
	}
	if len(d.Held) > 0 {
		section()
		fmt.Fprintln(w, "HELD")
		for _, l := range d.Held {
			fmt.Fprintln(w, l)
		}
	}
	if len(d.Ready) == 0 && (len(d.Waiting) > 0 || len(d.Held) > 0) {
		section()
		fmt.Fprintln(w, "WAIT")
		jl := map[string]graph.JobLine{}
		for _, j := range d.JobLines {
			jl[j.Step] = j
		}
		for _, l := range d.Waiting {
			step, _, _ := strings.Cut(l, ": ")
			if j, ok := jl[step]; ok {
				l = jobWaitLine(j)
			}
			fmt.Fprintln(w, l)
		}
		fmt.Fprintf(w, "wake: %s\n", f.Wake)
	}
	if len(printed) > 0 {
		fmt.Fprintf(w, "printed: %s\n", strings.Join(printed, " "))
	}
}

func jobWaitLine(j graph.JobLine) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: job %s ", j.Step, j.Job)
	switch {
	case j.Queued:
		fmt.Fprintf(&b, "queued (%s)", j.Reason)
	case j.Idle != "":
		fmt.Fprintf(&b, "running (idle: %s)", j.Idle)
	default:
		b.WriteString("running")
	}
	if !j.Deadline.IsZero() {
		fmt.Fprintf(&b, ", deadline %s", j.Deadline.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(&b, "; spindle wait %s", j.Job)
	if !j.Queued {
		fmt.Fprintf(&b, "; spindle logs %s", j.Job)
	}
	return b.String()
}

// writeNextStep prints one ready step for WriteNext.
func writeNextStep(w io.Writer, s model.Step, f NextFormat) {
	line := func(k, v string) { fmt.Fprintf(w, "%s: %s\n", k, v) }
	agent := s.Kind == model.StepKindAgent
	subagent := agent && s.Role != model.RoleController
	brief := s.Brief
	if brief == "" {
		brief = "not built; run spindle next"
	}
	fmt.Fprintf(w, "STEP %s\n", s.ID)
	line("kind", string(s.Kind))
	if s.Role != "" {
		line("role", string(s.Role))
	}
	if agent {
		line("model", s.Model)
		if s.Effort != "" {
			line("effort", s.Effort)
		}
	}
	if subagent {
		if f.AgentType != "" {
			line("agent type", f.AgentType)
		}
		fmt.Fprintln(w, "--- prompt (pass verbatim) ---")
		fmt.Fprintln(w, s.ID)
		if s.Template != "" {
			fmt.Fprintf(w, "Run spindle template %s and follow it.\n", s.Template)
		}
		fmt.Fprintf(w, "Brief: %s\n", brief)
		if s.Report != "" {
			fmt.Fprintf(w, "Report: %s (write this file before you hand back)\n", s.Report)
		}
		fmt.Fprintln(w, "--- end prompt ---")
	}
	if agent {
		line("brief", brief)
		if s.Report != "" {
			line("report", s.Report)
		}
	}
	switch {
	case s.Kind == model.StepKindCommand:
		line("done", "automatic: the engine records the result when the job ends")
	case subagent:
		line("done", fmt.Sprintf("spindle done %s %s", s.ID, f.AgentDoneFlags))
	case s.Kind == model.StepKindHuman:
		line("done", fmt.Sprintf("spindle done %s answered --file <answer.md>", s.ID))
	case s.Kind != model.StepKindAuto:
		line("done", fmt.Sprintf("spindle done %s <status>", s.ID))
	}
	if agent {
		line("advisor", fmt.Sprint(s.Advisor))
		resume := s.Resume
		if resume == "" {
			resume = "-"
		}
		line("resume", resume)
		if s.Template != "" {
			line("template", s.Template)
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
	if len(s.Statuses) > 0 {
		line("statuses", statusList(s.Statuses))
	}
	if s.Kind == model.StepKindControl {
		for _, st := range s.Statuses {
			if text := controlNext(s.ID, st); text != "" {
				line("next", fmt.Sprintf("%s: %s", st, text))
			}
		}
	}
}

// controlNext says what a control step's status does next; empty when the
// step has no such line.
func controlNext(id string, st model.Status) string {
	switch {
	case strings.HasPrefix(id, "job-") && strings.HasSuffix(id, "/chase"):
		switch st {
		case model.StatusAnswered:
			return "the job stays queued and its queue clock restarts"
		case model.StatusStopped:
			return "the job stops; its step runs again later as an infrastructure exit"
		}
	case strings.HasPrefix(id, "job-") && strings.HasSuffix(id, "/stop"):
		if st == model.StatusStopped {
			return "the job stops; the engine records it"
		}
	case strings.HasPrefix(id, "chase/"):
		switch st {
		case model.StatusAnswered:
			return "the agent keeps its step and gets a new deadline"
		case model.StatusStopped:
			return "the step is archived and emitted again"
		}
	}
	return ""
}

// WriteCheck prints one line per ready step id, then a pointer to spindle
// next; nothing when no step is ready.
func WriteCheck(w io.Writer, d graph.Decision) {
	if len(d.Ready) == 0 {
		return
	}
	for _, a := range d.Ready {
		fmt.Fprintln(w, a.Step.ID)
	}
	fmt.Fprintln(w, "run spindle next")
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
