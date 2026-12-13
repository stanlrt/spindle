package status

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/termwidth"
	"github.com/stanlrt/spindle/internal/workspace"
)

func TestLineAlertWidthCountsCells(t *testing.T) {
	s := &Snapshot{Active: true, Alert: &Alert{Kind: graph.AlertQueued, Step: "task-1/review", Reason: strings.Repeat("slow ", 20)}}
	for _, w := range []int{40, 60, 100} {
		got := RenderLine(s, LineEnv{Width: w})
		if n := termwidth.Width(got); n > w {
			t.Errorf("width %d: line takes %d cells: %q", w, n, got)
		}
	}
}

func TestLineASCIIReasonHasNoControlOrWideBytes(t *testing.T) {
	s := &Snapshot{Active: true, Alert: &Alert{Kind: graph.AlertNeedsYou, Step: "human/x", Reason: "bad \x1b[31m café\tend"}}
	got := RenderLine(s, LineEnv{Width: 100, ASCII: true})
	for _, r := range got {
		if r < 0x20 || r > 0x7e {
			t.Fatalf("non-ASCII rune %q in %q", r, got)
		}
	}
}

func TestLineAbandonedRunIsNotDone(t *testing.T) {
	s := &Snapshot{Active: false, Phase: string(graph.RunFinished), Outcome: string(model.StatusAbandoned)}
	if got := RenderLine(s, LineEnv{Width: 100, ASCII: true}); got != "x spindle abandoned" {
		t.Errorf("line = %q", got)
	}
	s.Outcome = string(model.StatusMerged)
	if got := RenderLine(s, LineEnv{Width: 100, ASCII: true}); got != "+ spindle done" {
		t.Errorf("line = %q", got)
	}
}

func TestPartialCostShows(t *testing.T) {
	usd := 1.5
	s := &Snapshot{Active: true, Percent: 10, CostUSD: &usd, CostPartial: true}
	if got := RenderLine(s, LineEnv{Width: 200, ASCII: true}); !strings.HasSuffix(got, "$1.50+") {
		t.Errorf("line = %q", got)
	}
	if got := RenderBrief(s, nil, clock()); !strings.Contains(got, "partial") {
		t.Errorf("brief = %q", got)
	}
}

func TestArchivedRecordsAreNotRunning(t *testing.T) {
	rs := &state.RunState{ID: "r", Steps: map[string]*state.StepRecord{
		"task-1/implement@r1": {Kind: model.StepKindAgent, State: state.StepRunning},
		"human/x@r1":          {Kind: model.StepKindHuman, State: state.StepRunning},
	}}
	if got, _ := runningOf(rs, nil); len(got) != 0 {
		t.Errorf("running = %v", got)
	}
	if a := humanAlert(rs); a != nil {
		t.Errorf("alert = %+v", a)
	}
}

func TestStatusCommandColorFlag(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	s := sampleSnapshot()
	s.Alert = &Alert{Kind: graph.AlertNeedsYou, Step: "human/x", Reason: "decide"}
	if err := Write(root, s); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	run := func(args ...string) (string, int) {
		var out, errb bytes.Buffer
		code := StatusCommand().Run(context.Background(), args, &out, &errb)
		return out.String(), code
	}
	if out, code := run("--line", "--color=always"); code != 0 || !strings.Contains(out, "\x1b[31m") {
		t.Errorf("always: %q (%d)", out, code)
	}
	if out, _ := run("--line", "--color=never"); strings.Contains(out, "\x1b[") {
		t.Errorf("never: %q", out)
	}
	if out, _ := run("--line", "--color=auto"); strings.Contains(out, "\x1b[") {
		t.Errorf("auto outside a terminal: %q", out)
	}
	if _, code := run("--line", "--color=blue"); code != 2 {
		t.Errorf("bad value exit %d", code)
	}
}
