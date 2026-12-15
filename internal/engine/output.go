package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
)

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// agentDoneFlags follow the step id on a non-controller agent's done line.
// agentStopDoneFlags replace them when the harness's agent-stop hook records
// the tokens (NextFormat.StopTokens).
const (
	agentStopDoneFlags = "--agent-id <id>"
	agentDoneFlags     = agentStopDoneFlags + " --tokens <n>"
)

// wakeLine tells the controller how to wait after a WAIT section.
const wakeLine = "start spindle wait in the background, then end the turn"

// humanWakeLine tells the controller how to wait when every wait is a human
// step: no spindle wait is needed, the answer arrives on resume.
const humanWakeLine = "end the turn: the answer arrives on resume, so no spindle wait is needed"

// promptNone fills an empty template, brief or report line in a subagent
// prompt, so the prompt never names a controller command.
const promptNone = "none"

// NextFormat tunes the harness-specific lines WriteNext prints.
type NextFormat struct {
	// AgentType is the subagent type printed for non-controller agent steps;
	// empty prints no agent-type line.
	AgentType string
	// StopTokens is true when the harness's agent-stop hook records each
	// agent's token counts, which spindle done merges from the step's facts:
	// the agent done line then has no --tokens.
	StopTokens bool
}

// WriteNext prints a decision for the controller: the plan note, when set,
// as its own first line (S17.4), then one block per ready step
// with the prompt to pass verbatim, then HELD, then WAIT with its wake line.
// After any steps the last line names every printed id.
func WriteNext(w io.Writer, d graph.Decision, f NextFormat) {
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
	if d.PlanNote != "" {
		section()
		fmt.Fprintln(w, oneLine(d.PlanNote))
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
			if j, ok := jl[graph.WaitStep(l)]; ok {
				l = jobWaitLine(j)
			}
			fmt.Fprintln(w, l)
		}
		wake := wakeLine
		if graph.OnlyHumanWaits(d.Waiting) {
			wake = humanWakeLine
		}
		fmt.Fprintf(w, "wake: %s\n", wake)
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
		} else {
			fmt.Fprintf(w, "Template: %s\n", promptNone)
		}
		promptBrief := s.Brief
		if promptBrief == "" {
			promptBrief = promptNone
		}
		fmt.Fprintf(w, "Brief: %s\n", promptBrief)
		if s.Report != "" {
			fmt.Fprintf(w, "Report: %s (write this file before you hand back)\n", s.Report)
		} else {
			fmt.Fprintf(w, "Report: %s\n", promptNone)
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
		flags := agentDoneFlags
		if f.StopTokens {
			flags = agentStopDoneFlags
		}
		line("done", fmt.Sprintf("spindle done %s %s", s.ID, flags))
	case s.Kind == model.StepKindHuman:
		line("done", fmt.Sprintf("spindle done %s answered --file <answer.md>", s.ID))
	case s.Kind != model.StepKindAuto:
		line("done", fmt.Sprintf("spindle done %s <status>", s.ID))
	}
	if s.Kind == model.StepKindHuman && len(s.Actions) > 0 {
		line("actions", strings.Join(s.Actions, " ")+" (set action in each question option)")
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
	_, action, isJob := graph.JobControl(id)
	_, isChase := graph.ChaseTarget(id)
	switch {
	case isJob && action == "chase":
		return chaseText(st,
			"the job stays queued and its queue clock restarts",
			"the job stops; its step runs again later as an infrastructure exit")
	case isChase:
		return chaseText(st,
			"the agent keeps its step and gets a new deadline",
			"the step is archived and emitted again")
	}
	return ""
}

// chaseText returns the answered or stopped line for a chase step's status;
// every other status has no line and returns empty.
func chaseText(st model.Status, answered, stopped string) string {
	switch st {
	case model.StatusAnswered:
		return answered
	case model.StatusStopped:
		return stopped
	case model.StatusDone, model.StatusDoneWithConcerns,
		model.StatusBlockedContext, model.StatusBlockedReasoning,
		model.StatusBlockedDesign, model.StatusNeedsContext,
		model.StatusPass, model.StatusPassMinor, model.StatusFail,
		model.StatusFixed, model.StatusNeedsHuman,
		model.StatusReplan, model.StatusGuidance, model.StatusReplanned,
		model.StatusMerged, model.StatusAbandoned:
		// No line for these statuses.
	}
	return ""
}

// WriteCheck prints one line per ready step id that is issued (a running
// record in the run state, R7), then one dispatch line per undispatched id
// (S2.3, S17.8), then, when a ready step is not issued yet, the single line
// run spindle next; it never prints an unissued step id, and nothing when no
// list has an id. issued comes from the caller's run state; undispatched is
// the list dispatchBlocks kept, never the decision's raw candidates.
func WriteCheck(w io.Writer, d graph.Decision, issued []string, undispatched ...string) {
	pending := false
	for _, a := range d.Ready {
		if slices.Contains(issued, a.Step.ID) {
			fmt.Fprintln(w, a.Step.ID)
		} else {
			pending = true
		}
	}
	for _, id := range undispatched {
		fmt.Fprintf(w, "dispatch %s: issued, no agent started (spindle next %s reprints it)\n", id, id)
	}
	if pending {
		fmt.Fprintln(w, "run spindle next")
	}
}

type jsonOut struct {
	Ready   []model.Step `json:"ready"`
	Waiting []string     `json:"waiting"`
	Done    bool         `json:"done"`
	// Undispatched lists the steps check blocks for (exit 2), so the JSON
	// says why the exit is 2.
	Undispatched []string `json:"undispatched,omitempty"`
}

// WriteJSON prints a decision as JSON.
func WriteJSON(w io.Writer, d graph.Decision) {
	out := jsonOut{Ready: []model.Step{}, Waiting: d.Waiting, Done: d.Done, Undispatched: d.Undispatched}
	if out.Waiting == nil {
		out.Waiting = []string{}
	}
	for _, a := range d.Ready {
		out.Ready = append(out.Ready, a.Step)
	}
	b, _ := json.Marshal(out)
	fmt.Fprintln(w, string(b))
}
