package engine

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
)

func nextText(d graph.Decision, f NextFormat) string {
	var b bytes.Buffer
	WriteNext(&b, d, f)
	return b.String()
}

func implementStep() model.Step {
	return model.Step{
		ID: "task-1/implement", Kind: model.StepKindAgent, Role: model.RoleImplementer,
		Model: "sonnet", Effort: "high", Advisor: true, Template: "implementer",
		Brief: "/r/briefs/task-1__implement.md", Report: "/r/reports/task-1__implement.md",
		Workers: 2, Reason: "first\n  try", Deadline: time.Date(2026, 12, 13, 10, 0, 0, 0, time.FixedZone("x", 3600)),
		Statuses: []model.Status{model.StatusDone, model.StatusDone + "-with-concerns"},
	}
}

func TestWriteNextOrderAndPrompt(t *testing.T) {
	d := graph.Decision{Ready: []graph.Action{{Step: implementStep()}}}
	got := nextText(d, NextFormat{AgentType: "general-purpose"})
	want := `STEP task-1/implement
kind: agent
role: implementer
model: sonnet
effort: high
agent type: general-purpose
--- prompt (pass verbatim) ---
task-1/implement
Run spindle template implementer and follow it.
Brief: /r/briefs/task-1__implement.md
Report: /r/reports/task-1__implement.md (write this file before you hand back)
--- end prompt ---
brief: /r/briefs/task-1__implement.md
report: /r/reports/task-1__implement.md
done: spindle done task-1/implement --agent-id <id> --tokens <n>
advisor: true
resume: -
template: implementer
workers: 2
reason: first try
deadline: 2026-12-13T09:00:00Z
statuses: done done-with-concerns
printed: task-1/implement
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteNextNoAgentTypeWhenEmpty(t *testing.T) {
	d := graph.Decision{Ready: []graph.Action{{Step: implementStep()}}}
	got := nextText(d, NextFormat{})
	if strings.Contains(got, "agent type:") {
		t.Errorf("agent type line with empty AgentType:\n%s", got)
	}
	if !strings.Contains(got, "done: spindle done task-1/implement --agent-id <id> --tokens <n>\n") {
		t.Errorf("done flags missing:\n%s", got)
	}
}

// R13: when the harness's agent-stop hook records the tokens, the done line
// has no --tokens.
func TestWriteNextStopTokensDropsTokensFlag(t *testing.T) {
	d := graph.Decision{Ready: []graph.Action{{Step: implementStep()}}}
	got := nextText(d, NextFormat{StopTokens: true})
	if !strings.Contains(got, "done: spindle done task-1/implement --agent-id <id>\n") || strings.Contains(got, "--tokens") {
		t.Errorf("done line with StopTokens:\n%s", got)
	}
}

func TestNextFormatStopTokens(t *testing.T) {
	e := newEnv(t)
	cfg, _, err := config.Load(e.root)
	if err != nil {
		t.Fatal(err)
	}
	withStopHarness(t, cfg.Harness, testStopDecoder)
	if f := nextFormat(e.root); !f.StopTokens {
		t.Errorf("nextFormat with the %s stop decoder = %+v, want StopTokens", cfg.Harness, f)
	}
	withStopHarness(t, cfg.Harness+"-other", testStopDecoder)
	if f := nextFormat(e.root); f.StopTokens {
		t.Errorf("nextFormat with another harness's stop decoder = %+v, want no StopTokens", f)
	}
}

func TestWriteNextControllerHasNoPrompt(t *testing.T) {
	s := model.Step{ID: "plan-review", Kind: model.StepKindAgent, Role: model.RoleController, Model: "opus",
		Brief: "/r/b.md", Statuses: []model.Status{model.StatusPass, model.StatusFail}}
	got := nextText(graph.Decision{Ready: []graph.Action{{Step: s}}}, NextFormat{AgentType: "general-purpose"})
	for _, bad := range []string{"--- prompt", "agent type:"} {
		if strings.Contains(got, bad) {
			t.Errorf("controller step prints %q:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "done: spindle done plan-review <status>\n") {
		t.Errorf("controller done line:\n%s", got)
	}
}

func TestWriteNextEmptyBrief(t *testing.T) {
	s := implementStep()
	s.Brief = ""
	got := nextText(graph.Decision{Ready: []graph.Action{{Step: s}}}, NextFormat{})
	if !strings.Contains(got, "\nbrief: not built; run spindle next\n") {
		t.Errorf("empty brief line:\n%s", got)
	}
	if strings.Contains(got, "brief: \n") || strings.Contains(got, "Brief: \n") {
		t.Errorf("empty brief printed:\n%s", got)
	}
}

func TestWriteNextHumanAndCommandDone(t *testing.T) {
	d := graph.Decision{Ready: []graph.Action{
		{Step: model.Step{ID: "human/q", Kind: model.StepKindHuman, Statuses: []model.Status{model.StatusAnswered}}},
		{Step: model.Step{ID: "task-1/code-check", Kind: model.StepKindCommand, Run: "go test ./..."}},
	}}
	got := nextText(d, NextFormat{})
	for _, w := range []string{
		"done: spindle done human/q answered --file <answer.md>\n",
		"done: automatic: the engine records the result when the job ends\nrun: go test ./...\n",
		"\n\nSTEP task-1/code-check\n",
		"printed: human/q task-1/code-check\n",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
	if !strings.HasSuffix(got, "printed: human/q task-1/code-check\n") {
		t.Errorf("printed is not the last line:\n%s", got)
	}
}

func TestWriteNextControlNextLines(t *testing.T) {
	both := []model.Status{model.StatusAnswered, model.StatusStopped}
	cases := []struct {
		step model.Step
		want []string
	}{
		{model.Step{ID: "job-j1/chase", Kind: model.StepKindControl, Statuses: both}, []string{
			"next: answered: the job stays queued and its queue clock restarts\n",
			"next: stopped: the job stops; its step runs again later as an infrastructure exit\n",
		}},
		{model.Step{ID: "chase/task-1/implement", Kind: model.StepKindControl, Statuses: both}, []string{
			"next: answered: the agent keeps its step and gets a new deadline\n",
			"next: stopped: the step is archived and emitted again\n",
		}},
	}
	for _, tc := range cases {
		got := nextText(graph.Decision{Ready: []graph.Action{{Step: tc.step}}}, NextFormat{})
		if n := strings.Count(got, "next: "); n != len(tc.want) {
			t.Errorf("%s: %d next lines, want %d:\n%s", tc.step.ID, n, len(tc.want), got)
		}
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: missing %q in:\n%s", tc.step.ID, w, got)
			}
		}
		if !strings.Contains(got, "done: spindle done "+tc.step.ID+" <status>\n") {
			t.Errorf("%s: done line:\n%s", tc.step.ID, got)
		}
	}
}

func TestWriteNextHeldAndWait(t *testing.T) {
	d := graph.Decision{Waiting: []string{"task-2/implement: running"}, Held: []string{"task-3/implement: writer cap 2"}}
	got := nextText(d, NextFormat{})
	want := `HELD
task-3/implement: writer cap 2

WAIT
task-2/implement: running
wake: start spindle wait in the background, then end the turn
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestWriteNextHeldWithReady(t *testing.T) {
	d := graph.Decision{Ready: []graph.Action{{Step: model.Step{ID: "finish", Kind: model.StepKindFinish}}},
		Held: []string{"task-3/implement: writer cap 2"}}
	got := nextText(d, NextFormat{})
	if !strings.Contains(got, "\n\nHELD\ntask-3/implement: writer cap 2\n") || strings.Contains(got, "WAIT") {
		t.Errorf("held with ready:\n%s", got)
	}
	if !strings.HasSuffix(got, "printed: finish\n") {
		t.Errorf("printed is not the last line:\n%s", got)
	}
}

func TestWriteNextJobLines(t *testing.T) {
	dl := time.Date(2026, 12, 13, 11, 30, 0, 0, time.FixedZone("x", 7200))
	d := graph.Decision{
		Waiting: []string{
			"task-1/code-check: job j1 running",
			"task-2/code-check: job j2 running (idle: stdin)",
			"task-3/code-check: queued (low memory)",
			"task-4/code-check: job j4 running",
			"task-5/implement: running",
		},
		JobLines: []graph.JobLine{
			{Step: "task-1/code-check", Job: "j1", Deadline: dl},
			{Step: "task-2/code-check", Job: "j2", Deadline: dl, Idle: "stdin"},
			{Step: "task-3/code-check", Job: "j3", Deadline: dl, Queued: true, Reason: "low memory"},
			{Step: "task-4/code-check", Job: "j4"},
		},
	}
	got := nextText(d, NextFormat{})
	want := `WAIT
task-1/code-check: job j1 running, deadline 2026-12-13T09:30:00Z; spindle wait j1; spindle logs j1
task-2/code-check: job j2 running (idle: stdin), deadline 2026-12-13T09:30:00Z; spindle wait j2; spindle logs j2
task-3/code-check: job j3 queued (low memory), deadline 2026-12-13T09:30:00Z; spindle wait j3
task-4/code-check: job j4 running; spindle wait j4; spindle logs j4
task-5/implement: running
wake: start spindle wait in the background, then end the turn
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "printed:") {
		t.Error("WAIT prints printed:")
	}
}

func TestWriteNextDone(t *testing.T) {
	if got := nextText(graph.Decision{Done: true}, NextFormat{}); got != "DONE\n" {
		t.Errorf("got %q", got)
	}
}

func TestWriteCheck(t *testing.T) {
	var b bytes.Buffer
	WriteCheck(&b, graph.Decision{Waiting: []string{"x: running"}}, nil)
	if b.Len() != 0 {
		t.Errorf("nothing ready printed %q", b.String())
	}
	ready := graph.Decision{Ready: []graph.Action{
		{Step: model.Step{ID: "task-1/review"}}, {Step: model.Step{ID: "task-2/implement"}},
	}}
	// Only unissued ready steps: one pointer line, never a step id.
	b.Reset()
	WriteCheck(&b, ready, nil)
	if want := "run spindle next\n"; b.String() != want {
		t.Errorf("unissued: got %q, want %q", b.String(), want)
	}
	// Issued and unissued together: the issued id, then the pointer.
	b.Reset()
	WriteCheck(&b, ready, []string{"task-2/implement", "task-9/fix"})
	if want := "task-2/implement\nrun spindle next\n"; b.String() != want {
		t.Errorf("issued and unissued: got %q, want %q", b.String(), want)
	}
	// Every ready step issued: the ids, no pointer.
	b.Reset()
	WriteCheck(&b, ready, []string{"task-1/review", "task-2/implement"})
	if want := "task-1/review\ntask-2/implement\n"; b.String() != want {
		t.Errorf("all issued: got %q, want %q", b.String(), want)
	}
}

func TestWriteNextEmptyPromptFields(t *testing.T) {
	s := implementStep()
	s.Brief, s.Template, s.Report = "", "", ""
	got := nextText(graph.Decision{Ready: []graph.Action{{Step: s}}}, NextFormat{})
	want := "--- prompt (pass verbatim) ---\ntask-1/implement\nTemplate: none\nBrief: none\nReport: none\n--- end prompt ---\n"
	if !strings.Contains(got, want) {
		t.Errorf("prompt with empty fields:\n%s\nwant block:\n%s", got, want)
	}
	start := strings.Index(got, "--- prompt")
	end := strings.Index(got, "--- end prompt ---")
	if start < 0 || end < start {
		t.Fatalf("no prompt block:\n%s", got)
	}
	if prompt := got[start:end]; strings.Contains(prompt, "run spindle next") || strings.Contains(prompt, "Run spindle template") {
		t.Errorf("prompt names a controller command:\n%s", prompt)
	}
}

func TestWriteNextHeldOnly(t *testing.T) {
	d := graph.Decision{Held: []string{"task-3/implement: writer cap 2"}}
	got := nextText(d, NextFormat{})
	want := `HELD
task-3/implement: writer cap 2

WAIT
wake: start spindle wait in the background, then end the turn
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// A WAIT section whose every wait is a human step tells the controller to end
// the turn: no spindle wait is armed for an answer that arrives on resume.
func TestNextWakeLineHumanOnly(t *testing.T) {
	human := nextText(graph.Decision{Waiting: []string{"human/plan-errors: waiting for answer"}}, NextFormat{})
	if !strings.Contains(human, "wake: "+humanWakeLine+"\n") || strings.Contains(human, "start spindle wait") {
		t.Errorf("human-only wait: wake line wrong:\n%s", human)
	}
	mixed := nextText(graph.Decision{Waiting: []string{"human/plan-errors: waiting for answer", "task-1/code-check: job j1 running"}}, NextFormat{})
	if !strings.Contains(mixed, "wake: "+wakeLine+"\n") {
		t.Errorf("mixed wait: wake line wrong:\n%s", mixed)
	}
}
