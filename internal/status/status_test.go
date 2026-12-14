package status

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/termwidth"
	"github.com/stanlrt/spindle/internal/workspace"
)

var update = flag.Bool("update", false, "rewrite golden files in testdata/golden/")

var t0 = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func fptr(f float64) *float64 { return &f }

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	if got != string(want) {
		t.Errorf("%s mismatch\n--- got ---\n%s--- want ---\n%s", name, got, want)
	}
}

func newRS(id string) *state.RunState {
	return &state.RunState{
		ID:      id,
		Created: t0.Add(-time.Hour),
		Steps:   map[string]*state.StepRecord{},
		Items:   map[model.TaskID]*state.ItemState{},
	}
}

func agentRec(st state.StepState) *state.StepRecord {
	return &state.StepRecord{Kind: model.StepKindAgent, State: st}
}

func TestBuildDecisionPath(t *testing.T) {
	rs := newRS("r1")
	rs.Steps["task-1/implement"] = agentRec("running")
	d := &graph.Decision{
		Ready: []graph.Action{
			{Step: model.Step{ID: "task-2/implement", Kind: model.StepKindAgent}},
			{Step: model.Step{ID: "size-check", Kind: model.StepKindAuto}},
			{Step: model.Step{ID: "task-1/implement", Kind: model.StepKindAgent}},
			{Step: model.Step{ID: "task-3/implement", Kind: model.StepKindAgent}},
		},
		Phase:    graph.RunTasks,
		Alert:    &graph.Alert{Kind: graph.AlertLate, Step: "chase/x", Reason: "late"},
		Progress: graph.Progress{Done: 3, Total: 10},
	}
	got := Build(nil, rs, d, nil, Cost{}, t0)
	want := []string{"task-2/implement", "task-3/implement"}
	if !reflect.DeepEqual(got.Next, want) {
		t.Errorf("next = %v, want %v", got.Next, want)
	}
	if got.Phase != "tasks" || got.Done != 3 || got.Total != 10 || got.Percent != 30 {
		t.Errorf("phase/done/total/percent = %s %d %d %d", got.Phase, got.Done, got.Total, got.Percent)
	}
	if got.Alert == nil || *got.Alert != (Alert{Kind: "late", Step: "chase/x", Reason: "late"}) {
		t.Errorf("alert = %+v", got.Alert)
	}
	if !reflect.DeepEqual(got.Running, []string{"task-1/implement"}) {
		t.Errorf("running = %v", got.Running)
	}
	if !got.Active || got.Schema != Schema || got.Run != "r1" || !got.Updated.Equal(t0) {
		t.Errorf("header = %+v", got)
	}
}

func TestBuildNilDecisionCarriesOver(t *testing.T) {
	prev := &Snapshot{
		Schema: Schema, Run: "r1", Phase: "tasks", Done: 4, Total: 8,
		Alert: &Alert{Kind: "needs-you", Step: "human/approve", Reason: "ok?"},
		Next:  []string{"task-2/implement", "task-3/implement", "task-4/implement"},
	}
	rs := newRS("r1")
	rs.Steps["task-2/implement"] = agentRec("running")
	rs.Steps["task-3/implement"] = agentRec("done")
	rs.Steps["human/approve"] = &state.StepRecord{Kind: model.StepKindHuman, State: "done"}
	got := Build(prev, rs, nil, nil, Cost{}, t0)
	if !reflect.DeepEqual(got.Next, []string{"task-4/implement"}) {
		t.Errorf("next = %v", got.Next)
	}
	if got.Phase != "tasks" || got.Done != 4 || got.Total != 8 || got.Percent != 50 {
		t.Errorf("carried phase/done/total/percent = %s %d %d %d", got.Phase, got.Done, got.Total, got.Percent)
	}
	if got.Alert != nil {
		t.Errorf("alert for a done human step should drop, got %+v", got.Alert)
	}
	if !reflect.DeepEqual(got.Running, []string{"task-2/implement"}) {
		t.Errorf("running = %v", got.Running)
	}
}

func TestBuildCarriedAlertKept(t *testing.T) {
	prev := &Snapshot{Schema: Schema, Run: "r1", Phase: "tasks",
		Alert: &Alert{Kind: "needs-you", Step: "human/approve", Reason: "ok?"}}
	rs := newRS("r1")
	rs.Steps["human/approve"] = &state.StepRecord{Kind: model.StepKindHuman, State: "running", Reason: "fresh"}
	got := Build(prev, rs, nil, nil, Cost{}, t0)
	if got.Alert == nil || got.Alert.Step != "human/approve" || got.Alert.Reason != "ok?" {
		t.Errorf("carried alert should stay, got %+v", got.Alert)
	}
}

func TestBuildNoPrevPlanning(t *testing.T) {
	got := Build(nil, newRS("r1"), nil, nil, Cost{}, t0)
	if got.Phase != "planning" || got.Alert != nil || got.Percent != 0 || got.Done != 0 || got.Total != 0 {
		t.Errorf("no-prev snapshot = %+v", got)
	}
	if got.Running == nil || got.Next == nil {
		t.Errorf("lists must not be nil: running=%#v next=%#v", got.Running, got.Next)
	}
}

func TestBuildRunningHumanNeedsYou(t *testing.T) {
	rs := newRS("r1")
	rs.Steps["human/b"] = &state.StepRecord{Kind: model.StepKindHuman, State: "running", Reason: "why b"}
	rs.Steps["human/a"] = &state.StepRecord{Kind: model.StepKindHuman, State: "running", Reason: "why a"}
	got := Build(nil, rs, nil, nil, Cost{}, t0)
	want := &Alert{Kind: "needs-you", Step: "human/a", Reason: "why a"}
	if got.Alert == nil || *got.Alert != *want {
		t.Errorf("alert = %+v, want %+v", got.Alert, want)
	}
}

// TestBuildControllerHumanNoAlert checks R9 in a write without a decision:
// human/fix-waves and human/parent-* are controller work, so they raise no
// needs-you alert, a carried late alert stays, and other human steps alert.
func TestBuildControllerHumanNoAlert(t *testing.T) {
	rs := newRS("r1")
	rs.Steps["human/fix-waves"] = &state.StepRecord{Kind: model.StepKindHuman, State: "running", Reason: "waves"}
	rs.Steps["human/parent-1"] = &state.StepRecord{Kind: model.StepKindHuman, State: "running", Reason: "parent"}
	if got := Build(nil, rs, nil, nil, Cost{}, t0); got.Alert != nil {
		t.Errorf("alert = %+v, want nil for controller work", got.Alert)
	}
	prev := &Snapshot{Schema: Schema, Run: "r1", Phase: "tasks",
		Alert: &Alert{Kind: "late", Step: "chase/x", Reason: "slow"}}
	got := Build(prev, rs, nil, nil, Cost{}, t0)
	if got.Alert == nil || *got.Alert != *prev.Alert {
		t.Errorf("alert = %+v, want carried late %+v", got.Alert, prev.Alert)
	}
	line := RenderLine(&got, LineEnv{Width: 120, ASCII: true})
	if line != "~ chase: slow" {
		t.Errorf("line = %q, want the late alert", line)
	}
	rs.Steps["human/context-1"] = &state.StepRecord{Kind: model.StepKindHuman, State: "running", Reason: "ctx"}
	got = Build(prev, rs, nil, nil, Cost{}, t0)
	if want := (Alert{Kind: "needs-you", Step: "human/context-1", Reason: "ctx"}); got.Alert == nil || *got.Alert != want {
		t.Errorf("alert = %+v, want %+v", got.Alert, want)
	}
}

// TestRenderControllerHumanAsNext checks that a ready human/fix-waves shows
// as the next controller step on the normal line, not as an alert. It drives
// Build with the ready decision, so the next ids come from the engine path.
func TestRenderControllerHumanAsNext(t *testing.T) {
	rs := &state.RunState{ID: "r1", Steps: map[string]*state.StepRecord{}}
	d := graph.Decision{Ready: []graph.Action{{Step: model.Step{ID: "human/fix-waves", Kind: model.StepKindHuman}}}}
	s := Build(nil, rs, &d, nil, Cost{}, t0)
	if s.Alert != nil || !slices.Contains(s.Next, "human/fix-waves") {
		t.Fatalf("snapshot next %v alert %+v, want human/fix-waves as next and no alert", s.Next, s.Alert)
	}
	out := RenderLine(&s, LineEnv{Width: 120, ASCII: true})
	if strings.Contains(out, "needs you") || !strings.Contains(out, "human/fix-waves") {
		t.Errorf("line = %q, want human/fix-waves as next and no alert", out)
	}
}

func TestBuildPercent(t *testing.T) {
	cases := []struct {
		name        string
		done, total int
		finished    bool
		want        int
		phase       string
	}{
		{"floor", 1, 3, false, 33, "tasks"},
		{"floor high", 2, 3, false, 66, "tasks"},
		{"cap below 100", 8, 8, false, 99, "tasks"},
		{"finished is 100", 8, 8, true, 100, "finished"},
		{"no steps", 0, 0, false, 0, "tasks"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rs := newRS("r1")
			if c.finished {
				fin := t0
				rs.Finished = &fin
				rs.Outcome = "merged"
			}
			prev := &Snapshot{Schema: Schema, Run: "r1", Phase: "tasks", Done: c.done, Total: c.total}
			got := Build(prev, rs, nil, nil, Cost{}, t0)
			if got.Percent != c.want {
				t.Errorf("percent = %d, want %d", got.Percent, c.want)
			}
			if got.Phase != c.phase {
				t.Errorf("phase = %q, want %q", got.Phase, c.phase)
			}
		})
	}
}

func TestBuildFinishedRun(t *testing.T) {
	rs := newRS("r1")
	fin := t0
	rs.Finished = &fin
	rs.Outcome = "merged"
	d := &graph.Decision{Done: true, Phase: graph.RunFinished, Progress: graph.Progress{Done: 5, Total: 5}}
	got := Build(nil, rs, d, nil, Cost{USD: fptr(1.5)}, t0)
	if got.Active || got.Outcome != "merged" || got.Phase != "finished" || got.Percent != 100 {
		t.Errorf("finished snapshot = %+v", got)
	}
}

func TestBuildBatch(t *testing.T) {
	rs := newRS("r1")
	rs.Batches = [][]model.TaskID{{"1"}, {"2"}}
	rs.Items["1"] = &state.ItemState{Committed: true}
	if got := Build(nil, rs, nil, nil, Cost{}, t0).Batch; got != "2/2" {
		t.Errorf("batch = %q, want 2/2", got)
	}
	rs.Items["2"] = &state.ItemState{Committed: true}
	if got := Build(nil, rs, nil, nil, Cost{}, t0).Batch; got != "" {
		t.Errorf("all committed batch = %q, want empty", got)
	}
	rs.Batches = nil
	if got := Build(nil, rs, nil, nil, Cost{}, t0).Batch; got != "" {
		t.Errorf("no batches batch = %q, want empty", got)
	}
}

func TestBuildLiveCommandsInRunning(t *testing.T) {
	rs := newRS("r1")
	rs.Steps["task-2/implement"] = agentRec("running")
	rs.Steps["task-2/code-check"] = &state.StepRecord{Kind: model.StepKindCommand, State: "running"}
	got := Build(nil, rs, nil, []string{"task-2/code-check", "task-2/implement"}, Cost{}, t0)
	want := []string{"task-2/code-check", "task-2/implement"}
	if !reflect.DeepEqual(got.Running, want) {
		t.Errorf("running = %v, want %v (sorted, no duplicates)", got.Running, want)
	}
	if wantJobs := []string{"task-2/code-check"}; !reflect.DeepEqual(got.Jobs, wantJobs) {
		t.Errorf("jobs = %v, want %v (live commands that are not agents)", got.Jobs, wantJobs)
	}
}

func TestBuildCostAndOutcome(t *testing.T) {
	rs := newRS("r1")
	got := Build(nil, rs, nil, nil, Cost{USD: fptr(2.25), Estimated: true}, t0)
	if got.CostUSD == nil || *got.CostUSD != 2.25 || !got.CostEstimated {
		t.Errorf("cost = %v %v", got.CostUSD, got.CostEstimated)
	}
}

func TestWriteSkipsIdenticalContent(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	s := sampleSnapshot()
	if err := Write(root, s); err != nil {
		t.Fatal(err)
	}
	path := workspace.StatusFile(root)
	old := t0.Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	same := s
	same.Updated = s.Updated.Add(5 * time.Minute)
	if err := Write(root, same); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(old) {
		t.Errorf("identical content rewrote the file: mtime %v", fi.ModTime())
	}

	changed := s
	changed.Percent = 43
	if err := Write(root, changed); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Percent != 43 {
		t.Errorf("changed content not written: percent %d", got.Percent)
	}
}

func TestReadCases(t *testing.T) {
	root := t.TempDir()
	if got, err := Read(root); got != nil || err != nil {
		t.Errorf("missing file: got %v, %v; want nil, nil", got, err)
	}
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	path := workspace.StatusFile(root)
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root); err == nil {
		t.Errorf("bad JSON: want error")
	}
	future := `{"schema": 2, "run": "r1", "active": true}`
	if err := os.WriteFile(path, []byte(future), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(root); err == nil {
		t.Errorf("future schema: want error")
	}
	nulls := `{"schema": 1, "run": "r1", "active": true, "running": null, "next": null}`
	if err := os.WriteFile(path, []byte(nulls), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Running == nil || got.Next == nil {
		t.Errorf("null lists should read as empty, got %#v %#v", got.Running, got.Next)
	}
}

func sampleSnapshot() Snapshot {
	return Snapshot{
		Schema:  Schema,
		Run:     "engine-core",
		Active:  true,
		Updated: t0,
		Phase:   "tasks",
		Alert:   &Alert{Kind: "needs-you", Step: "human/approve-plan", Reason: "approve the plan"},
		Percent: 42,
		Done:    21,
		Total:   50,
		Batch:   "2/4",
		Running: []string{"task-7/implement", "task-8/review"},
		Next:    []string{"task-9/implement", "task-10/implement"},
		CostUSD: fptr(3.5),
	}
}

func TestSnapshotJSONGolden(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, sampleSnapshot()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(workspace.StatusFile(root))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "snapshot.json", string(b))
}

func TestSnapshotNullAlertAndCost(t *testing.T) {
	s := Snapshot{Schema: Schema, Run: "r1", Active: true, Updated: t0, Phase: "planning",
		Running: []string{}, Next: []string{}}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"alert":null`, `"cost_usd":null`, `"running":[]`, `"next":[]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("json %s lacks %s", b, want)
		}
	}
	if strings.Contains(string(b), `"outcome"`) || strings.Contains(string(b), `"batch"`) || strings.Contains(string(b), `"eta"`) {
		t.Errorf("json has omitted or forbidden keys: %s", b)
	}
}

func lineSnap() Snapshot {
	s := sampleSnapshot()
	s.Alert = nil
	s.Percent = 63
	s.Batch = "4/5"
	s.Running = []string{"task-7/implement", "task-8/review", "task-9/implement"}
	s.Next = []string{"task-11/review", "task-12/implement"}
	s.CostUSD = fptr(4.10)
	return s
}

func needsSnap() Snapshot {
	s := lineSnap()
	s.Alert = &Alert{Kind: "needs-you", Step: "human/approve-plan", Reason: "approve the plan\n  for run 7"}
	return s
}

func lateSnap() Snapshot {
	s := lineSnap()
	s.Alert = &Alert{Kind: "late", Step: "chase/task-8", Reason: "task-8/review passed its deadline"}
	return s
}

func queuedSnap() Snapshot {
	s := lineSnap()
	s.Alert = &Alert{Kind: "queued", Step: "task-12/implement", Reason: "waits for a job slot"}
	return s
}

func doneSnap() Snapshot {
	s := lineSnap()
	s.Active = false
	s.Phase = "finished"
	s.Outcome = "merged"
	s.Percent = 100
	return s
}

func TestRenderLineGoldens(t *testing.T) {
	uni := func(w int) LineEnv { return LineEnv{Width: w} }
	cases := []struct {
		name string
		snap Snapshot
		env  LineEnv
	}{
		{"line-wide", lineSnap(), uni(120)},
		{"line-medium", lineSnap(), uni(80)},
		{"line-narrow", lineSnap(), uni(79)},
		{"line-unknown-width", lineSnap(), uni(0)},
		{"line-wide-needs-you", needsSnap(), uni(120)},
		{"line-medium-needs-you", needsSnap(), uni(100)},
		{"line-narrow-needs-you", needsSnap(), uni(40)},
		{"line-medium-late", lateSnap(), uni(100)},
		{"line-narrow-queued", queuedSnap(), uni(40)},
		{"line-wide-done", doneSnap(), uni(140)},
		{"line-ascii-wide", lineSnap(), LineEnv{Width: 130, ASCII: true}},
		{"line-ascii-narrow-needs-you", needsSnap(), LineEnv{Width: 20, ASCII: true}},
		{"line-color-needs-you", needsSnap(), LineEnv{Width: 120, Color: true}},
		{"line-color-late", lateSnap(), LineEnv{Width: 100, Color: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := RenderLine(&c.snap, c.env)
			if strings.Contains(got, "\n") {
				t.Errorf("line has a newline: %q", got)
			}
			if c.env.Width > 0 && utf8.RuneCountInString(got) > c.env.Width {
				t.Errorf("line is %d runes, width %d: %q", utf8.RuneCountInString(got), c.env.Width, got)
			}
			if c.env.ASCII {
				for i := 0; i < len(got); i++ {
					if got[i] >= 0x80 {
						t.Errorf("ASCII line has byte %#x: %q", got[i], got)
						break
					}
				}
			}
			if !c.env.Color && strings.Contains(got, "\x1b") {
				t.Errorf("uncoloured line has an escape: %q", got)
			}
			golden(t, c.name+".txt", got+"\n")
		})
	}
}

func TestRenderLineSilentOutsideRun(t *testing.T) {
	env := LineEnv{Width: 120}
	if got := RenderLine(nil, env); got != "" {
		t.Errorf("nil snapshot = %q, want empty", got)
	}
	inactive := lineSnap()
	inactive.Active = false
	if got := RenderLine(&inactive, env); got != "" {
		t.Errorf("inactive, not finished = %q, want empty", got)
	}
}

func TestRenderLineNeverExceedsWidth(t *testing.T) {
	long := lineSnap()
	long.Next = []string{"task-with-a-very-long-identifier-name/implement-review-round-three-of-five"}
	variants := map[string]Snapshot{
		"normal": lineSnap(), "needs": needsSnap(), "late": lateSnap(),
		"queued": queuedSnap(), "done": doneSnap(), "long": long,
	}
	for w := 1; w <= 130; w++ {
		for name, snap := range variants {
			for _, ascii := range []bool{false, true} {
				got := RenderLine(&snap, LineEnv{Width: w, ASCII: ascii})
				if n := utf8.RuneCountInString(got); n > w {
					t.Fatalf("%s width %d ascii %v: %d runes: %q", name, w, ascii, n, got)
				}
			}
		}
	}
}

func TestRenderLineColour(t *testing.T) {
	needs := RenderLine(ptrSnap(needsSnap()), LineEnv{Width: 120, Color: true})
	if !strings.HasPrefix(needs, "\x1b[31m") || !strings.HasSuffix(needs, "\x1b[0m") {
		t.Errorf("needs-you not red-wrapped: %q", needs)
	}
	late := RenderLine(ptrSnap(lateSnap()), LineEnv{Width: 120, Color: true})
	if !strings.HasPrefix(late, "\x1b[33m") {
		t.Errorf("late not yellow: %q", late)
	}
	abandoned := doneSnap()
	abandoned.Outcome = string(model.StatusAbandoned)
	for _, c := range []struct {
		name string
		snap Snapshot
		want string
	}{
		{"done bold green", doneSnap(), "\x1b[1;32m✓ spindle done\x1b[0m"},
		{"abandoned grey", abandoned, "\x1b[90m✕ spindle abandoned\x1b[0m"},
		{"spinner cyan", lineSnap(), "\x1b[36m◐\x1b[0m "},
		{"batch blue", lineSnap(), "\x1b[34m◆ batch 4/5\x1b[0m"},
		{"agents green", lineSnap(), "\x1b[32m●●●\x1b[0m"},
		{"next dim", lineSnap(), "\x1b[2m→ review task 11\x1b[0m"},
		{"cost magenta", lineSnap(), "\x1b[35m$4.10\x1b[0m"},
		{"separator grey", lineSnap(), "\x1b[90m·\x1b[0m"},
		{"percent cyan", lineSnap(), "\x1b[36m63%\x1b[0m"},
		{"empty cells grey", lineSnap(), "\x1b[90m▱▱▱▱\x1b[0m"},
	} {
		got := RenderLine(ptrSnap(c.snap), LineEnv{Width: 120, Color: true})
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: %q lacks %q", c.name, got, c.want)
		}
	}
	jobs := lineSnap()
	jobs.Running = []string{"task-7/implement", "task-8/code-check"}
	jobs.Jobs = []string{"task-8/code-check"}
	if got := RenderLine(ptrSnap(jobs), LineEnv{Width: 120, Color: true}); !strings.Contains(got, "\x1b[32m●\x1b[0m\x1b[33m■\x1b[0m") {
		t.Errorf("agent and job glyphs not green then yellow: %q", got)
	}
	none := lineSnap()
	none.Running = nil
	if got := RenderLine(ptrSnap(none), LineEnv{Width: 120, Color: true}); !strings.Contains(got, "\x1b[90m○\x1b[0m") {
		t.Errorf("nothing running not grey ○: %q", got)
	}
	if got := RenderLine(ptrSnap(lineSnap()), LineEnv{Width: 120}); strings.Contains(got, "\x1b") {
		t.Errorf("colour off has an escape: %q", got)
	}
}

// TestRenderLineBarColour pins the percent colour at the edges: grey below
// 25, cyan from 25 to 89, green from 90. Wide bar: 10 cells.
func TestRenderLineBarColour(t *testing.T) {
	for _, c := range []struct {
		pct    int
		code   string
		filled int
	}{
		{24, "\x1b[90m", 2},
		{25, "\x1b[36m", 3},
		{89, "\x1b[36m", 9},
		{90, "\x1b[32m", 9},
	} {
		s := &Snapshot{Active: true, Percent: c.pct, Running: []string{"task-1/implement"}}
		got := RenderLine(s, LineEnv{Width: 120, Color: true})
		wantBar := c.code + strings.Repeat("▰", c.filled) + "\x1b[0m" + "\x1b[90m" + strings.Repeat("▱", 10-c.filled) + "\x1b[0m"
		wantPct := c.code + fmt.Sprintf("%d%%", c.pct) + "\x1b[0m"
		if !strings.Contains(got, wantBar) || !strings.Contains(got, wantPct) {
			t.Errorf("%d%%: %q lacks %q or %q", c.pct, got, wantBar, wantPct)
		}
	}
}

// TestRenderLineRunningGlyphs covers 0, 5 and 6 agents with 0 and 1 jobs at
// each tier. Narrow always counts; the other tiers repeat up to five. A count
// on either kind joins the kinds with one space.
func TestRenderLineRunningGlyphs(t *testing.T) {
	cases := []struct {
		agents, jobs int
		wide, narrow string
	}{
		{0, 0, "○", "○"},
		{5, 0, "●●●●●", "●5"},
		{6, 0, "●6", "●6"},
		{0, 1, "■", "■1"},
		{5, 1, "●●●●●■", "●5 ■1"},
		{6, 1, "●6 ■", "●6 ■1"},
		{2, 7, "●● ■7", "●2 ■7"},
	}
	for _, c := range cases {
		s := &Snapshot{Active: true, Percent: 50}
		for i := range c.agents {
			s.Running = append(s.Running, fmt.Sprintf("task-%d/implement", i+1))
		}
		for i := range c.jobs {
			id := fmt.Sprintf("task-%d/code-check", 90+i)
			s.Running = append(s.Running, id)
			s.Jobs = append(s.Jobs, id)
		}
		for _, tier := range []struct {
			width int
			want  string
			sep   string
		}{{140, c.wide, " · "}, {100, c.wide, " · "}, {40, c.narrow, " "}} {
			got := stripANSI(RenderLine(s, LineEnv{Width: tier.width, Color: true}))
			if !strings.HasSuffix(got, tier.sep+tier.want) {
				t.Errorf("%d agents %d jobs width %d: %q lacks suffix %q", c.agents, c.jobs, tier.width, got, tier.sep+tier.want)
			}
			if plain := RenderLine(s, LineEnv{Width: tier.width}); strings.Contains(plain, "\x1b") {
				t.Errorf("colour off has an escape: %q", plain)
			}
		}
	}
}

// TestRenderLineDropOrder: with colour on, a long next step keeps the line
// under each width; percent and running always stay, and the cost goes
// before the next step.
func TestRenderLineDropOrder(t *testing.T) {
	s := lineSnap()
	s.Next = []string{"task-11/" + strings.Repeat("review-", 8) + "round"}
	for w := 60; w <= 140; w++ {
		got := stripANSI(RenderLine(&s, LineEnv{Width: w, Color: true}))
		if !strings.Contains(got, "63%") || !strings.Contains(got, "●") {
			t.Errorf("width %d: %q lost percent or running", w, got)
		}
		if strings.Contains(got, "$") && !strings.Contains(got, "→") {
			t.Errorf("width %d: %q keeps cost but drops next", w, got)
		}
		if strings.Contains(got, "→") && !strings.Contains(got, "◆") && w >= 80 {
			t.Errorf("width %d: %q keeps next but drops batch", w, got)
		}
		if n := termwidth.Width(got); n > w {
			t.Errorf("width %d: %d cells %q", w, n, got)
		}
	}
}

func stripANSI(s string) string {
	return regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(s, "")
}

func ptrSnap(s Snapshot) *Snapshot { return &s }

func TestLineEnvFor(t *testing.T) {
	saved := clock
	clock = func() time.Time { return time.Unix(6, 0) } // frame is the unix time; glyphs.spin takes it mod 4
	t.Cleanup(func() { clock = saved })

	env := func(kv map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := kv[k]; return v, ok }
	}
	cases := []struct {
		name string
		kv   map[string]string
		tty  bool
		want LineEnv
	}{
		{"unset", nil, false, LineEnv{Frame: 6}},
		{"columns", map[string]string{"COLUMNS": " 132 "}, false, LineEnv{Width: 132, Frame: 6}},
		{"columns junk", map[string]string{"COLUMNS": "wide"}, false, LineEnv{Frame: 6}},
		{"columns zero", map[string]string{"COLUMNS": "0"}, false, LineEnv{Frame: 6}},
		{"ascii flag", map[string]string{"SPINDLE_ASCII": "1"}, false, LineEnv{ASCII: true, Frame: 6}},
		{"ascii linux term", map[string]string{"TERM": "linux"}, false, LineEnv{ASCII: true, Frame: 6}},
		{"ascii dumb term", map[string]string{"TERM": "dumb"}, false, LineEnv{ASCII: true, Frame: 6}},
		{"term xterm not ascii", map[string]string{"TERM": "xterm-256color"}, true, LineEnv{Color: true, Frame: 6}},
		{"colour on tty", map[string]string{}, true, LineEnv{Color: true, Frame: 6}},
		{"no colour without tty", map[string]string{}, false, LineEnv{Frame: 6}},
		{"NO_COLOR set", map[string]string{"NO_COLOR": ""}, true, LineEnv{Frame: 6}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := LineEnvFor(env(c.kv), c.tty); got != c.want {
				t.Errorf("LineEnvFor = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestRenderBriefGoldens(t *testing.T) {
	saved := clock
	clock = func() time.Time { return t0.Add(12*time.Minute + 30*time.Second) }
	t.Cleanup(func() { clock = saved })

	base := sampleSnapshot()
	var evs []state.LedgerEvent
	evs = append(evs, state.LedgerEvent{Time: t0.Add(-time.Hour), Kind: state.KindCommit, Task: "0", Text: "old"})
	for i := 1; i <= 12; i++ {
		evs = append(evs, state.LedgerEvent{Time: t0.Add(time.Duration(i) * time.Minute), Kind: state.KindCommit,
			Task: model.TaskID(string(rune('a' + i - 1))), Text: "c"})
	}
	evs = append(evs, state.LedgerEvent{Time: t0.Add(30 * time.Minute), Kind: state.KindNote, Task: "z", Text: "n"})
	since := t0.Add(-30 * time.Minute)

	golden(t, "brief-no-since.txt", RenderBrief(&base, evs, time.Time{})+"\n")
	golden(t, "brief-since.txt", RenderBrief(&base, evs, since)+"\n")

	fin := base
	fin.Active = false
	fin.Outcome = "merged"
	fin.Phase = "finished"
	fin.Percent = 100
	fin.Done, fin.Total = 50, 50
	fin.Batch = ""
	fin.Alert = nil
	fin.Next = nil
	fin.Running = nil
	golden(t, "brief-finished.txt", RenderBrief(&fin, nil, time.Time{})+"\n")

	unpriced := base
	unpriced.CostUSD = nil
	unpriced.Alert = nil
	out := RenderBrief(&unpriced, nil, time.Time{})
	if !strings.Contains(out, "cost so far: unpriced") || !strings.Contains(out, "blockers: none") {
		t.Errorf("unpriced/no-blocker brief = %q", out)
	}
	if got := RenderBrief(nil, nil, time.Time{}); got != "" {
		t.Errorf("nil brief = %q, want empty", got)
	}
}

func TestStatusCommandWalksUp(t *testing.T) {
	saved := clock
	clock = func() time.Time { return t0.Add(time.Minute) }
	t.Cleanup(func() { clock = saved })

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	s := sampleSnapshot()
	if err := Write(root, s); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(root, "sub", "deep")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(deep)

	var out, errb bytes.Buffer
	cmd := StatusCommand()
	if code := cmd.Run(context.Background(), []string{"--line"}, &out, &errb); code != 0 {
		t.Fatalf("--line exit %d, stderr %q", code, errb.String())
	}
	if out.String() != RenderLine(&s, LineEnvFor(os.LookupEnv, false))+"\n" {
		t.Errorf("--line output %q", out.String())
	}

	out.Reset()
	if code := cmd.Run(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("bare status exit %d, stderr %q", code, errb.String())
	}
	if out.String() != RenderBrief(&s, nil, time.Time{})+"\n" {
		t.Errorf("bare status output %q", out.String())
	}
}

func TestStatusCommandBriefReadsLedger(t *testing.T) {
	saved := clock
	clock = func() time.Time { return t0.Add(time.Minute) }
	t.Cleanup(func() { clock = saved })

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	s := sampleSnapshot()
	if err := Write(root, s); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	st := state.Open(root, s.Run)
	if err := os.MkdirAll(st.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ev := state.LedgerEvent{Time: t0.Add(5 * time.Minute), Kind: state.KindCommit, Task: "3", Text: "c"}
	if err := st.AppendLedger(ev); err != nil {
		t.Fatal(err)
	}
	since := t0.Add(time.Minute)
	var out, errb bytes.Buffer
	args := []string{"--brief", "--since", since.Format(time.RFC3339)}
	if code := StatusCommand().Run(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	want := RenderBrief(&s, []state.LedgerEvent{ev}, since) + "\n"
	if out.String() != want {
		t.Errorf("brief output\n%s\nwant\n%s", out.String(), want)
	}
	if !strings.Contains(out.String(), "done since "+since.Format(time.RFC3339)+": 3") {
		t.Errorf("brief lacks the done-since line: %q", out.String())
	}
}

func TestStatusCommandMalformedAndMissing(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	cmd := StatusCommand()

	var out, errb bytes.Buffer
	if code := cmd.Run(context.Background(), []string{"--brief"}, &out, &errb); code != 0 || out.Len() != 0 || errb.Len() != 0 {
		t.Errorf("missing snapshot --brief: code %d out %q err %q", code, out.String(), errb.String())
	}

	if err := os.WriteFile(workspace.StatusFile(root), []byte("{garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := cmd.Run(context.Background(), []string{"--line"}, &out, &errb); code != 0 || out.Len() != 0 {
		t.Errorf("--line on malformed: code %d out %q", code, out.String())
	}
	out.Reset()
	errb.Reset()
	if code := cmd.Run(context.Background(), []string{"--brief"}, &out, &errb); code != 1 || out.Len() != 0 {
		t.Errorf("--brief on malformed: code %d out %q", code, out.String())
	}
	if strings.Count(errb.String(), "\n") != 1 {
		t.Errorf("--brief on malformed wants one stderr line, got %q", errb.String())
	}
}

func TestBuildNeedsYouBeatsCarriedLate(t *testing.T) {
	prev := &Snapshot{Schema: Schema, Run: "r1", Phase: "tasks",
		Alert: &Alert{Kind: "late", Step: "chase/x", Reason: "slow"}}
	rs := newRS("r1")
	rs.Steps["human/approve"] = &state.StepRecord{Kind: model.StepKindHuman, State: "running", Reason: "approve"}
	got := Build(prev, rs, nil, nil, Cost{}, t0)
	if got.Alert == nil || *got.Alert != (Alert{Kind: "needs-you", Step: "human/approve", Reason: "approve"}) {
		t.Errorf("alert = %+v, want needs-you over carried late", got.Alert)
	}
}

func TestBuildCarriedLateSurvivesWhileRunning(t *testing.T) {
	prev := &Snapshot{Schema: Schema, Run: "r1", Phase: "tasks",
		Alert: &Alert{Kind: "late", Step: "chase/x", Reason: "slow"}}
	rs := newRS("r1")
	rs.Steps["chase/x"] = &state.StepRecord{Kind: model.StepKindCommand, State: "running"}
	got := Build(prev, rs, nil, nil, Cost{}, t0)
	if got.Alert == nil || *got.Alert != (Alert{Kind: "late", Step: "chase/x", Reason: "slow"}) {
		t.Errorf("alert = %+v, want carried late kept", got.Alert)
	}
}

func TestRenderBriefMultilineReason(t *testing.T) {
	s := sampleSnapshot()
	s.Alert = &Alert{Kind: "needs-you", Step: "human/q", Reason: "approve\nthe plan\n\tnow"}
	out := RenderBrief(&s, nil, time.Time{})
	if n := strings.Count(out, "\n"); n > 6 {
		t.Errorf("brief has %d newlines, max 6:\n%s", n, out)
	}
	if !strings.Contains(out, "blockers: needs-you human/q: approve the plan now") {
		t.Errorf("reason not collapsed:\n%s", out)
	}
}

func TestRenderBriefReasonCapped(t *testing.T) {
	s := sampleSnapshot()
	s.Alert = &Alert{Kind: "needs-you", Step: "human/q", Reason: strings.Repeat("word ", 80)}
	out := RenderBrief(&s, nil, time.Time{})
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "blockers:") {
			if len(line) > 130 || !strings.HasSuffix(line, "...") {
				t.Errorf("blockers line not capped: %d bytes %q", len(line), line)
			}
			return
		}
	}
	t.Errorf("no blockers line:\n%s", out)
}

func TestRenderBriefCapsIDLists(t *testing.T) {
	s := sampleSnapshot()
	s.Running = nil
	s.Next = nil
	for i := 1; i <= 12; i++ {
		s.Running = append(s.Running, fmt.Sprintf("task-%02d/implement", i))
	}
	out := RenderBrief(&s, nil, time.Time{})
	if !strings.Contains(out, "running: task-01/implement, task-02/implement") || !strings.Contains(out, ", +2") {
		t.Errorf("running list not capped at ten:\n%s", out)
	}
	if !strings.Contains(out, "next: none") {
		t.Errorf("empty next not none:\n%s", out)
	}
}

func TestRenderBriefFinishedNoBatch(t *testing.T) {
	s := sampleSnapshot()
	s.Active = false
	s.Outcome = "abandoned"
	s.Phase = "finished"
	s.Batch = "2/4"
	out := RenderBrief(&s, nil, time.Time{})
	if strings.Contains(out, "batch") || !strings.Contains(out, "finished: abandoned)") || strings.Contains(out, "\n") {
		t.Errorf("finished brief = %q", out)
	}
}

func TestStatusCommandFlagErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, sampleSnapshot()); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	cmd := StatusCommand()
	var out, errb bytes.Buffer
	if code := cmd.Run(context.Background(), []string{"--line", "--brief"}, &out, &errb); code != 2 {
		t.Errorf("--line --brief exit %d, want 2", code)
	}
	if code := cmd.Run(context.Background(), []string{"--brief", "--since", "yesterday"}, &out, &errb); code != 2 {
		t.Errorf("bad --since exit %d, want 2", code)
	}
}

func TestStatusCommandLineInactive(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	s := sampleSnapshot()
	s.Active = false
	s.Alert = nil
	if err := Write(root, s); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	var out, errb bytes.Buffer
	if code := StatusCommand().Run(context.Background(), []string{"--line"}, &out, &errb); code != 0 || out.Len() != 0 {
		t.Errorf("--line on inactive, not finished: code %d out %q", code, out.String())
	}
}

// TestRenderLineASCIIGlyphs pins the ASCII agent, job, none and spinner
// glyphs, which no golden covers.
func TestRenderLineASCIIGlyphs(t *testing.T) {
	s := lineSnap()
	s.Running = []string{"task-7/implement", "task-8/code-check"}
	s.Jobs = []string{"task-8/code-check"}
	if got := RenderLine(&s, LineEnv{Width: 130, ASCII: true, Frame: 1}); !strings.HasPrefix(got, "/ spindle") || !strings.Contains(got, "*%") {
		t.Errorf("ascii agent and job line = %q, want frame / and *%%", got)
	}
	s.Running = nil
	s.Jobs = nil
	if got := RenderLine(&s, LineEnv{Width: 130, ASCII: true, Frame: 3}); !strings.HasPrefix(got, `\ spindle`) || !strings.Contains(got, "o") {
		t.Errorf("ascii none line = %q, want frame \\ and o", got)
	}
}

// TestJobsKeySurvivesWriteRead checks that the jobs key reaches status.json
// through Build and Write, survives Read, and still shows the job glyph.
func TestJobsKeySurvivesWriteRead(t *testing.T) {
	rs := newRS("r1")
	rs.Steps["task-2/implement"] = agentRec("running")
	rs.Steps["task-2/code-check"] = &state.StepRecord{Kind: model.StepKindCommand, State: "running"}
	built := Build(nil, rs, nil, []string{"task-2/code-check", "task-2/implement"}, Cost{}, t0)
	root := t.TempDir()
	if err := Write(root, built); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(workspace.StatusFile(root))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"jobs"`) {
		t.Errorf("status.json lacks the jobs key: %s", raw)
	}
	got, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("Read found no status.json")
	}
	if want := []string{"task-2/code-check"}; !reflect.DeepEqual(got.Jobs, want) {
		t.Errorf("jobs after Read = %v, want %v", got.Jobs, want)
	}
	if line := stripANSI(RenderLine(got, LineEnv{Width: 120, Color: true})); !strings.Contains(line, "●■") {
		t.Errorf("line after Read = %q, want the agent and job glyphs", line)
	}
}
