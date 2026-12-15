package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// testDispatchHarness is the configured harness of the test runs (the
// config default); the tests register it as a dispatch-fact harness.
const testDispatchHarness = "claude-code"

// startTwoWriters starts a plan run with two independent leaves and returns
// after the pass that marks both implement steps running.
func startTwoWriters(t *testing.T) *env {
	t.Helper()
	RegisterDispatchHarness(testDispatchHarness)
	e := newEnv(t)
	e.startPlan(tk{"1", "A", files("a.txt"), "test = \"true\"\nrisk = []\n"}, tk{"2", "B", files("b.txt"), "test = \"true\"\nrisk = []\n"})
	e.next()
	_, rs := e.rs()
	for _, id := range []string{"task-1/implement", "task-2/implement"} {
		if r := rs.Steps[id]; r == nil || r.State != state.StepRunning || r.Kind != model.StepKindAgent {
			t.Fatalf("%s is not a running agent step: %+v", id, r)
		}
	}
	return e
}

// writeDispatchFact writes the fact check-shell writes for an agent call.
func writeDispatchFact(t *testing.T, e *env, step string, attempt int, at time.Time, harness string) {
	t.Helper()
	st, _ := e.rs()
	path := st.DispatchPath(step, attempt)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]string{"dispatched": at.UTC().Format(time.RFC3339), "harness": harness})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// dispatchCheck runs the read-only pass of spindle check with the dispatch
// block: readDispatch, facts, Decide, dispatchBlocks. A non-empty harness
// replaces the configured one.
func dispatchCheck(t *testing.T, e *env, harness string) (graph.Decision, []string) {
	t.Helper()
	p, err := openPass(context.Background(), e.root, e.opts(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if harness != "" {
		p.cfg.Harness = harness
	}
	p.readDispatch()
	in, err := p.facts()
	if err != nil {
		t.Fatal(err)
	}
	d := graph.Decide(in)
	return d, p.dispatchBlocks(&d)
}

// lockedReadDispatch runs readDispatch in a locked pass and saves.
func lockedReadDispatch(t *testing.T, e *env) {
	t.Helper()
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	p.readDispatch()
	if err := p.save(); err != nil {
		t.Fatal(err)
	}
}

// editStep changes one record of the active run.
func editStep(t *testing.T, e *env, id string, f func(r *state.StepRecord)) {
	t.Helper()
	st, _ := e.rs()
	err := st.Update(func(rs *state.RunState) error {
		f(rs.Steps[id])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// dispatchBlockCount reads the block counter of step's attempt; 0 when
// missing.
func dispatchBlockCount(t *testing.T, e *env, step string, attempt int) int {
	t.Helper()
	st, _ := e.rs()
	return readBlockCount(st.DispatchPath(step, attempt) + blocksSuffix)
}

func TestDispatchSetsRecord(t *testing.T) {
	e := startTwoWriters(t)
	t1 := time.Date(2026, 12, 13, 1, 2, 3, 0, time.UTC)
	writeDispatchFact(t, e, "task-1/implement", 1, t1, testDispatchHarness)
	lockedReadDispatch(t, e)
	_, rs := e.rs()
	if got := rs.Steps["task-1/implement"].Dispatched; got == nil || !got.Equal(t1) {
		t.Fatalf("task-1 Dispatched = %v, want %v", got, t1)
	}
	if got := rs.Steps["task-2/implement"].Dispatched; got != nil {
		t.Fatalf("task-2 has no fact: Dispatched = %v", got)
	}
	// The first fact stays: a later fact of the same attempt changes nothing.
	writeDispatchFact(t, e, "task-1/implement", 1, t1.Add(time.Hour), testDispatchHarness)
	lockedReadDispatch(t, e)
	if _, rs = e.rs(); !rs.Steps["task-1/implement"].Dispatched.Equal(t1) {
		t.Fatalf("Dispatched moved to %v", rs.Steps["task-1/implement"].Dispatched)
	}
	// Attempt 2 with only an attempt-1 fact is not dispatched.
	editStep(t, e, "task-2/implement", func(r *state.StepRecord) { r.Attempt = 2 })
	writeDispatchFact(t, e, "task-2/implement", 1, t1, testDispatchHarness)
	lockedReadDispatch(t, e)
	if _, rs = e.rs(); rs.Steps["task-2/implement"].Dispatched != nil {
		t.Fatalf("attempt 2 took the attempt-1 fact: %v", rs.Steps["task-2/implement"].Dispatched)
	}
	// An archived record never takes a fact.
	arch := "task-2/implement" + state.ArchiveMarker + "1"
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		r := *rs.Steps["task-2/implement"]
		r.Attempt = 1
		rs.Steps[arch] = &r
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writeDispatchFact(t, e, arch, 1, t1, testDispatchHarness)
	lockedReadDispatch(t, e)
	if _, rs = e.rs(); rs.Steps[arch].Dispatched != nil {
		t.Fatalf("archived record took a fact: %v", rs.Steps[arch].Dispatched)
	}
	// A read-only pass sets the record in memory only.
	writeDispatchFact(t, e, "task-2/implement", 2, t1, testDispatchHarness)
	before := e.fileState()
	dispatchCheck(t, e, "")
	if after := e.fileState(); after["state"] != before["state"] {
		t.Fatal("a read-only pass saved the dispatch time")
	}
}

func TestUndispatchedBlocksCheck(t *testing.T) {
	e := startTwoWriters(t)
	writeDispatchFact(t, e, "task-1/implement", 1, e.clock, testDispatchHarness)
	before := e.fileState()
	d, kept := dispatchCheck(t, e, "")
	if want := []string{"task-2/implement"}; !slices.Equal(kept, want) {
		t.Fatalf("kept = %v, want %v (candidates %v)", kept, want, d.Undispatched)
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != 1 {
		t.Fatalf("block count = %d, want 1", n)
	}
	if after := e.fileState(); !mapsEqual(before, after) {
		t.Fatalf("check wrote more than the block counter:\nbefore %v\nafter  %v", before, after)
	}
	var b bytes.Buffer
	WriteCheck(&b, d, nil, kept...)
	want := "dispatch task-2/implement: issued, no agent started (spindle next task-2/implement reprints it)\n"
	if len(d.Ready) > 0 {
		t.Fatalf("unexpected ready steps %v", e.ids(d))
	}
	if b.String() != want {
		t.Fatalf("check output %q, want %q", b.String(), want)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// The JSON of check names the undispatched steps it blocks for (7.5).
func TestWriteJSONNamesUndispatched(t *testing.T) {
	var b bytes.Buffer
	WriteJSON(&b, graph.Decision{Undispatched: []string{"task-2/implement"}})
	if want := `"undispatched":["task-2/implement"]`; !strings.Contains(b.String(), want) {
		t.Errorf("JSON = %s, want %s", b.String(), want)
	}
	b.Reset()
	WriteJSON(&b, graph.Decision{})
	if strings.Contains(b.String(), "undispatched") {
		t.Errorf("empty decision JSON names undispatched: %s", b.String())
	}
}

func TestUndispatchedNeedsHarnessFact(t *testing.T) {
	noBlocks := func(t *testing.T, e *env) {
		t.Helper()
		st, _ := e.rs()
		entries, err := os.ReadDir(filepath.Join(st.Dir, "dispatch"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		for _, en := range entries {
			if strings.HasSuffix(en.Name(), blocksSuffix) {
				t.Fatalf("check wrote %s", en.Name())
			}
		}
	}
	t.Run("no fact", func(t *testing.T) {
		e := startTwoWriters(t)
		if d, kept := dispatchCheck(t, e, ""); kept != nil || d.Undispatched != nil {
			t.Fatalf("kept %v, candidates %v", kept, d.Undispatched)
		}
		noBlocks(t, e)
	})
	t.Run("fact of another harness", func(t *testing.T) {
		e := startTwoWriters(t)
		writeDispatchFact(t, e, "task-1/implement", 1, e.clock, "spindle-test-other-harness")
		if _, kept := dispatchCheck(t, e, ""); kept != nil {
			t.Fatalf("kept %v", kept)
		}
		noBlocks(t, e)
	})
	t.Run("harness not registered", func(t *testing.T) {
		e := startTwoWriters(t)
		const h = "spindle-test-unregistered-harness"
		writeDispatchFact(t, e, "task-1/implement", 1, e.clock, h)
		if _, kept := dispatchCheck(t, e, h); kept != nil {
			t.Fatalf("kept %v", kept)
		}
		noBlocks(t, e)
	})
}

func TestUndispatchedCapTwo(t *testing.T) {
	e := startTwoWriters(t)
	writeDispatchFact(t, e, "task-1/implement", 1, e.clock, testDispatchHarness)
	for i, want := range [][]string{{"task-2/implement"}, {"task-2/implement"}, nil} {
		if _, kept := dispatchCheck(t, e, ""); !slices.Equal(kept, want) {
			t.Fatalf("check %d: kept %v, want %v", i+1, kept, want)
		}
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != dispatchBlockCap {
		t.Fatalf("block count = %d, want %d", n, dispatchBlockCap)
	}
	capNotes := func() int {
		n := 0
		for _, ev := range e.ledger() {
			if ev.Kind == state.KindNote && ev.Step == "task-2/implement" && strings.Contains(ev.Text, "dispatch block cap") {
				n++
			}
		}
		return n
	}
	if n := capNotes(); n != 0 {
		t.Fatalf("check wrote %d ledger notes", n)
	}
	lockedReadDispatch(t, e)
	if n := capNotes(); n != 1 {
		t.Fatalf("cap notes after the locked pass = %d, want 1", n)
	}
	lockedReadDispatch(t, e)
	if n := capNotes(); n != 1 {
		t.Fatalf("cap notes after a second locked pass = %d, want 1", n)
	}
	if _, kept := dispatchCheck(t, e, ""); kept != nil {
		t.Fatalf("check after the note kept %v", kept)
	}
}

func TestUndispatchedSkipsResumedAndController(t *testing.T) {
	e := startTwoWriters(t)
	writeDispatchFact(t, e, "task-1/implement", 1, e.clock, testDispatchHarness)
	editStep(t, e, "task-2/implement", func(r *state.StepRecord) { r.Resume = "agent-1" })
	if _, kept := dispatchCheck(t, e, ""); kept != nil {
		t.Fatalf("resumed step kept: %v", kept)
	}
	editStep(t, e, "task-2/implement", func(r *state.StepRecord) { r.Resume, r.Role = "", model.RoleController })
	if _, kept := dispatchCheck(t, e, ""); kept != nil {
		t.Fatalf("controller step kept: %v", kept)
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != 0 {
		t.Fatalf("block count = %d, want 0", n)
	}
}

func TestWriteCheckDispatchLines(t *testing.T) {
	line := func(id string) string {
		return "dispatch " + id + ": issued, no agent started (spindle next " + id + " reprints it)\n"
	}
	var b bytes.Buffer
	d := graph.Decision{Ready: []graph.Action{{Step: model.Step{ID: "task-1/review"}}}, Undispatched: []string{"task-3/implement"}}
	WriteCheck(&b, d, nil, "task-2/implement")
	if want := line("task-2/implement") + "run spindle next\n"; b.String() != want {
		t.Errorf("unissued ready and undispatched: got %q, want %q", b.String(), want)
	}
	b.Reset()
	WriteCheck(&b, d, []string{"task-1/review"}, "task-2/implement")
	if want := "task-1/review\n" + line("task-2/implement"); b.String() != want {
		t.Errorf("issued ready and undispatched: got %q, want %q", b.String(), want)
	}
	b.Reset()
	WriteCheck(&b, graph.Decision{Waiting: []string{"x: running"}}, nil, "task-2/implement", "task-4/review")
	if want := line("task-2/implement") + line("task-4/review"); b.String() != want {
		t.Errorf("undispatched only: got %q, want %q", b.String(), want)
	}
	// The candidates of the decision alone print nothing: only the kept ids do.
	b.Reset()
	WriteCheck(&b, graph.Decision{Undispatched: []string{"task-2/implement"}}, nil)
	if b.Len() != 0 {
		t.Errorf("candidates printed %q", b.String())
	}
}

func TestWriteNextPlanNote(t *testing.T) {
	base := graph.Decision{Waiting: []string{"task-1/implement: running"}}
	noted := base
	noted.PlanNote = "plan: edit not adopted: task 3: no files (1 more)"
	without, with := nextText(base, NextFormat{}), nextText(noted, NextFormat{})
	if strings.Contains(without, "plan:") {
		t.Fatalf("no note, but printed %q", without)
	}
	if want := noted.PlanNote + "\n\n" + without; with != want {
		t.Fatalf("got %q, want %q", with, want)
	}
	// With a ready step the note still prints on its own line.
	noted.Ready = []graph.Action{{Step: implementStep()}}
	if got := nextText(noted, NextFormat{}); !strings.Contains(got, "\n"+noted.PlanNote+"\n") && !strings.HasPrefix(got, noted.PlanNote+"\n") {
		t.Fatalf("note missing in %q", got)
	}
	if got := nextText(graph.Decision{Done: true, PlanNote: "plan: x"}, NextFormat{}); got != "DONE\n" {
		t.Fatalf("done printed %q", got)
	}
}

func TestHumanActionsLine(t *testing.T) {
	human := model.Step{ID: "human/fix-waves", Kind: model.StepKindHuman, Statuses: []model.Status{model.StatusAnswered}}
	plain := nextText(graph.Decision{Ready: []graph.Action{{Step: human}}}, NextFormat{})
	if strings.Contains(plain, "actions:") {
		t.Fatalf("no actions, but printed %q", plain)
	}
	human.Actions = []string{"wave", "abandon"}
	got := nextText(graph.Decision{Ready: []graph.Action{{Step: human}}}, NextFormat{})
	const line = "actions: wave abandon (set action in each question option)\n"
	if !strings.Contains(got, line) {
		t.Fatalf("missing %q in:\n%s", line, got)
	}
	if strings.Replace(got, line, "", 1) != plain {
		t.Fatalf("the actions line changed other output:\n%s\nvs\n%s", got, plain)
	}
	// Only a human step prints it.
	agent := implementStep()
	agent.Actions = []string{"wave"}
	if got := nextText(graph.Decision{Ready: []graph.Action{{Step: agent}}}, NextFormat{}); strings.Contains(got, "actions:") {
		t.Fatalf("agent step printed actions:\n%s", got)
	}
}

// TestUndispatchedCapParallel runs many checks of one step at once: the
// counter is counted under its lock, so the step is blocked at most twice.
func TestUndispatchedCapParallel(t *testing.T) {
	e := startTwoWriters(t)
	writeDispatchFact(t, e, "task-1/implement", 1, e.clock, testDispatchHarness)
	d, _ := dispatchCheck(t, e, "")
	// dispatchCheck counted one block; start the race from a zero counter.
	st, _ := e.rs()
	if err := os.Remove(st.DispatchPath("task-2/implement", 1) + blocksSuffix); err != nil {
		t.Fatal(err)
	}
	const checks = 8
	opts := e.opts()
	var (
		wg      sync.WaitGroup
		start   = make(chan struct{})
		mu      sync.Mutex
		blocked int
		errs    []error
	)
	for range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := openPass(context.Background(), e.root, opts, false)
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
				return
			}
			defer p.close()
			<-start
			kept := p.dispatchBlocks(&d)
			mu.Lock()
			blocked += len(kept)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if blocked != dispatchBlockCap {
		t.Fatalf("%d concurrent checks blocked %d times, want %d", checks, blocked, dispatchBlockCap)
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != dispatchBlockCap {
		t.Fatalf("block count = %d, want %d", n, dispatchBlockCap)
	}
}

// TestUndispatchedCapNoteBumpFails: a counter that cannot move past the cap
// writes no cap note, so locked passes never repeat it.
func TestUndispatchedCapNoteBumpFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	e := startTwoWriters(t)
	writeDispatchFact(t, e, "task-1/implement", 1, e.clock, testDispatchHarness)
	dispatchCheck(t, e, "")
	dispatchCheck(t, e, "")
	st, _ := e.rs()
	dir := filepath.Dir(st.DispatchPath("task-2/implement", 1))
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	lockedReadDispatch(t, e)
	lockedReadDispatch(t, e)
	for _, ev := range e.ledger() {
		if ev.Kind == state.KindNote && strings.Contains(ev.Text, "dispatch block cap") {
			t.Fatalf("cap note written while the counter could not move: %q", ev.Text)
		}
	}
	if n := dispatchBlockCount(t, e, "task-2/implement", 1); n != dispatchBlockCap {
		t.Fatalf("block count = %d, want %d", n, dispatchBlockCap)
	}
}

// TestReviewBriefNamesImplementerReport checks R10: a task review brief
// names the implementer report path.
func TestReviewBriefNamesImplementerReport(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	impl := e.step(d, "task-1/implement")
	e.write("a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	b, err := os.ReadFile(e.step(e.next(), "task-1/review").Brief)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\n## Implementer report\n\n"+impl.Report+"\n") {
		t.Errorf("review brief does not name the implementer report %s:\n%s", impl.Report, b)
	}
}
