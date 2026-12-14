package engine

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/state"
)

func intp(v int) *int { return &v }

// TestDoneReportFacts checks that done takes the agent id and token counts
// from the stored facts and refuses a flag that differs from one.
func TestDoneReportFacts(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	st := e.rsStore()
	if err := st.WriteFacts(s.ID, state.StepFacts{AgentID: "agent-7", InputTokens: intp(10), OutputTokens: intp(20)}); err != nil {
		t.Fatal(err)
	}
	e.write("a.txt", "1\n")
	e.reportFor(s, writerDone)

	for _, c := range []struct {
		opts DoneOpts
		want string
	}{
		{DoneOpts{InputTokens: intp(11)}, "--input-tokens 11 does not match the observed 10"},
		{DoneOpts{OutputTokens: intp(21)}, "--output-tokens 21 does not match the observed 20"},
		{DoneOpts{AgentID: "agent-8"}, "--agent-id agent-8 does not match the observed agent-7"},
	} {
		if err := e.done(s.ID, "", c.opts); err == nil || err.Error() != c.want {
			t.Errorf("done %+v: err = %v, want %q", c.opts, err, c.want)
		}
	}
	if _, rs := e.rs(); rs.Steps[s.ID].State != state.StepRunning {
		t.Fatalf("a refused done changed the step: %s", rs.Steps[s.ID].State)
	}

	// A matching flag passes; a total beside split facts is kept, not
	// compared with their sum.
	e.mustDone(s.ID, "", DoneOpts{InputTokens: intp(10), Tokens: intp(99)})
	_, rs := e.rs()
	r := rs.Steps[s.ID]
	if r.AgentID != "agent-7" || r.InputTokens == nil || *r.InputTokens != 10 ||
		r.OutputTokens == nil || *r.OutputTokens != 20 || r.Tokens == nil || *r.Tokens != 99 {
		t.Errorf("record = agent %q in %v out %v total %v", r.AgentID, r.InputTokens, r.OutputTokens, r.Tokens)
	}
}

// TestDoneReportTotalFact checks a stored total against the --tokens flag.
func TestDoneReportTotalFact(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	if err := e.rsStore().WriteFacts(s.ID, state.StepFacts{Tokens: intp(500)}); err != nil {
		t.Fatal(err)
	}
	e.write("a.txt", "1\n")
	e.reportFor(s, writerDone)
	if err := e.done(s.ID, "", DoneOpts{Tokens: intp(499)}); err == nil || err.Error() != "--tokens 499 does not match the observed 500" {
		t.Errorf("mismatch: %v", err)
	}
	e.mustDone(s.ID, "", DoneOpts{AgentID: "given"})
	_, rs := e.rs()
	r := rs.Steps[s.ID]
	if r.AgentID != "given" || r.Tokens == nil || *r.Tokens != 500 || r.InputTokens != nil || r.OutputTokens != nil {
		t.Errorf("record = agent %q in %v out %v total %v", r.AgentID, r.InputTokens, r.OutputTokens, r.Tokens)
	}
}

// TestDoneReportFriction checks that each friction entry becomes one ledger
// event and that the run summary lists them.
func TestDoneReportFriction(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	e.write("a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone+"friction = [\"lock wait was long\", \"step id typed by hand\"]\n")

	var got []string
	for _, ev := range e.ledger() {
		if ev.Kind == state.KindFriction {
			if ev.Step != "task-1/implement" || ev.Task != "1" {
				t.Errorf("friction event step %q task %q", ev.Step, ev.Task)
			}
			got = append(got, ev.Text)
		}
	}
	if want := []string{"lock wait was long", "step id typed by hand"}; !slices.Equal(got, want) {
		t.Fatalf("friction events = %q, want %q", got, want)
	}

	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	err = p.writeSummary(e.clock)
	p.close()
	if err != nil {
		t.Fatal(err)
	}
	sums, _, err := metrics.ReadRunSummaries(e.root)
	if err != nil || len(sums) != 1 {
		t.Fatalf("summaries = %d, %v", len(sums), err)
	}
	want := []string{"task-1/implement: lock wait was long", "task-1/implement: step id typed by hand"}
	if !slices.Equal(sums[0].Friction, want) {
		t.Errorf("summary friction = %q, want %q", sums[0].Friction, want)
	}
}

// TestBriefRunLine checks that a writer brief of a leaf ends with the run
// line of its test, single quotes escaped, and a review brief has none.
func TestBriefRunLine(t *testing.T) {
	e := newEnv(t)
	e.startPlan(tk{"1", "One", files("a.txt"), "test = \"echo 'hi' && true\"\nrisk = []\n"})
	d := e.next()
	b, err := os.ReadFile(e.step(d, "task-1/implement").Brief)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n\n## Run\n\nspindle run --step task-1/implement -- sh -c 'echo '\\''hi'\\'' && true'\n\nCopy this line; never type a step id.\n"
	if !strings.HasSuffix(string(b), want) {
		t.Errorf("implement brief does not end with the run line:\n%s", b)
	}

	e.write("a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	rv, err := os.ReadFile(e.step(e.next(), "task-1/review").Brief)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rv), "## Run") {
		t.Errorf("review brief has a run section:\n%s", rv)
	}
}

// TestBriefRunLineFixer checks that a fixer brief emitted after a failed
// review ends with the run line of its own step id.
func TestBriefRunLineFixer(t *testing.T) {
	e := newEnv(t)
	e.startPlan(tk{"1", "One", files("a.txt"), "test = \"echo fixed\"\nrisk = []\n"})
	d := e.next()
	e.write("a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	d = e.next()
	e.reportFor(e.step(d, "task-1/review"), finalFail)
	e.mustDone("task-1/review", "", DoneOpts{})
	b, err := os.ReadFile(e.step(e.next(), "task-1/fix-1").Brief)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n\n## Run\n\nspindle run --step task-1/fix-1 -- sh -c 'echo fixed'\n\nCopy this line; never type a step id.\n"
	if !strings.HasSuffix(string(b), want) {
		t.Errorf("fix brief does not end with the run line:\n%s", b)
	}
}

// TestBriefNotBuiltNote checks that a brief that cannot be written leaves a
// ledger note before Next fails.
func TestBriefNotBuiltNote(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	// A directory where the brief file goes makes the write fail.
	if err := os.MkdirAll(e.rsStore().BriefPath("task-1/implement", 1), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Next(context.Background(), e.root, e.opts()); err == nil || !strings.Contains(err.Error(), "task-1/implement") {
		t.Fatalf("Next: %v", err)
	}
	if !e.hasLedger(state.KindNote, "brief for task-1/implement not built: ") {
		t.Errorf("no brief-failure note in the ledger: %+v", e.ledger())
	}
}
