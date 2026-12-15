package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// The final commit holds every reviewed edit of every fix wave since the last
// final commit: waves whose re-review failed and waves that ended blocked.

const finalFail = "status = \"fail\"\n\n[[finding]]\nseverity = \"important\"\npath = \"a.txt\"\nsummary = \"bad\"\n"

// finalReviews records the ready final reviews from stage at onward: review
// with body, and refactor passing when it is ready. A refactor that passed
// is not issued again after a done wave (R11). It returns the next free
// stage.
func (e *env) finalReviews(at int, body string) int {
	e.t.Helper()
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		e.t.Fatal(err)
	}
	ids := []string{"final/review"}
	e.reportFor(e.step(d, "final/review"), body)
	if slices.Contains(e.ids(d), "final/refactor") {
		e.reportFor(e.step(d, "final/refactor"), reviewPass)
		ids = append(ids, "final/refactor")
	}
	for i, id := range ids {
		if err := Done(context.Background(), e.root, id, "", DoneOpts{}, stageAt(at+1+i)); err != nil {
			e.t.Fatal(err)
		}
	}
	return at + 3
}

// refactorAttempts returns the attempt number of the live final/refactor
// record, 0 when there is none.
func (e *env) refactorAttempts() int {
	e.t.Helper()
	_, rs := e.rs()
	if r := rs.Steps["final/refactor"]; r != nil {
		return r.Attempt
	}
	return 0
}

// fixWave runs the ready fix wave id at stage at: it writes rel and reports
// body. It returns the next free stage.
func (e *env) fixWave(at int, id, rel, content, body string) int {
	e.t.Helper()
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		e.t.Fatal(err)
	}
	s := e.step(d, id)
	e.write(rel, content)
	e.reportFor(s, body)
	if err := Done(context.Background(), e.root, id, "", DoneOpts{}, stageAt(at+1)); err != nil {
		e.t.Fatal(err)
	}
	return at + 2
}

// assertCommitted checks that the next pass commits the wave with exactly
// want, leaves the tree clean and moves on to the gates or finish.
func (e *env) assertCommitted(at int, want string) graph.Decision {
	e.t.Helper()
	before := e.git("rev-parse", "HEAD")
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		e.t.Fatal(err)
	}
	if e.git("rev-parse", "HEAD") == before {
		e.t.Fatalf("no wave commit; ready %v", e.ids(d))
	}
	if got := e.git("show", "--name-only", "--format=", "HEAD"); got != want {
		e.t.Errorf("wave commit holds %q, want %q", got, want)
	}
	if !strings.Contains(e.git("log", "-1", "--format=%B"), "Spindle-Wave: ") {
		e.t.Errorf("HEAD is not a wave commit: %s", e.git("log", "-1", "--format=%B"))
	}
	if st := e.git("status", "--porcelain", "--", "a.txt", "b.txt"); st != "" {
		e.t.Errorf("uncommitted after the wave commit: %q", st)
	}
	if slices.Contains(e.ids(d), "human/stuck") {
		e.t.Errorf("run stuck after the wave commit: %v", e.ids(d))
	}
	return d
}

func TestFinalCommitHoldsEveryFailedWave(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	at := e.finalReviews(1, finalFail)
	at = e.fixWave(at, "final/fix-1", "a.txt", "fix1\n", writerDone)
	at = e.finalReviews(at, finalFail)
	at = e.fixWave(at, "final/fix-2", "b.txt", "fix2\n", writerDone)
	at = e.finalReviews(at, reviewPass)
	// The refactor passed in attempt 1: no done wave issues it again (R11).
	if n := e.refactorAttempts(); n != 1 {
		t.Errorf("final/refactor attempt %d, want 1", n)
	}
	e.assertCommitted(at, "a.txt\nb.txt")
	if n := strings.Count(e.git("log", "--format=%B"), "Spindle-Wave: "); n != 1 {
		t.Errorf("%d wave commits, want 1", n)
	}
}

func TestFinalCommitHoldsBlockedWaveWrites(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	at := e.finalReviews(1, finalFail)
	at = e.fixWave(at, "final/fix-1", "a.txt", "partial\n", "status = \"blocked-context\"\n")
	at = e.finalReviews(at, reviewPass)
	// A blocked wave keeps today's re-review: the refactor runs again.
	if n := e.refactorAttempts(); n != 2 {
		t.Errorf("final/refactor attempt %d, want 2", n)
	}
	e.assertCommitted(at, "a.txt")
}

// withGate commits a config with one always gate, so a gate failure can
// start a wave after a wave commit.
func withGate(t *testing.T) *env {
	e := loadStall(t, "sequential-final-checks")
	e.write("spindle.toml", "[gates]\nalways = [{ name = \"lint\", cmd = \"true\" }]\n")
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "gate")
	return e
}

// gateResult records gate/lint as finished with status at stage at.
func (e *env) gateResult(at int, status model.Status) {
	e.t.Helper()
	st, _ := e.rs()
	end := stageAt(at).Now()
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps["gate/lint"] = &state.StepRecord{ID: "gate/lint", Kind: model.StepKindCommand, State: state.StepDone, Status: status, Started: end, Ended: end}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

func waveCommits(e *env) int { return strings.Count(e.git("log", "--format=%B"), "Spindle-Wave: ") }

// A wave committed after a passing re-review is not committed again: the
// next wave's commit holds only the new wave's edits.
func TestSecondFinalCommitHoldsOnlyNewWave(t *testing.T) {
	e := withGate(t)
	at := e.finalReviews(1, finalFail)
	at = e.fixWave(at, "final/fix-1", "a.txt", "fix1\n", writerDone)
	at = e.finalReviews(at, reviewPass)
	d := e.assertCommitted(at, "a.txt")
	e.step(d, "gate/lint")
	e.gateResult(at+1, model.StatusFail)
	at = e.fixWave(at+2, "final/fix-2", "b.txt", "fix2\n", writerDone)
	at = e.finalReviews(at, reviewPass)
	// Both waves ended done and the refactor passed in attempt 1 (R11).
	if n := e.refactorAttempts(); n != 1 {
		t.Errorf("final/refactor attempt %d, want 1", n)
	}
	e.assertCommitted(at, "b.txt")
	if n := waveCommits(e); n != 2 {
		t.Errorf("%d wave commits, want 2", n)
	}
}

// A blocked wave committed after a passing re-review and retried after a
// gate failure gets its commit step again; the second commit holds only the
// retry's edits.
func TestRetriedBlockedWaveCommitsAgain(t *testing.T) {
	e := withGate(t)
	at := e.finalReviews(1, finalFail)
	at = e.fixWave(at, "final/fix-1", "a.txt", "partial\n", "status = \"blocked-context\"\n")
	at = e.finalReviews(at, reviewPass)
	if n := e.refactorAttempts(); n != 2 {
		t.Errorf("final/refactor attempt %d after the blocked wave, want 2", n)
	}
	d := e.assertCommitted(at, "a.txt")
	e.step(d, "gate/lint")
	e.gateResult(at+1, model.StatusFail)
	d, err := Next(context.Background(), e.root, stageAt(at+2))
	if err != nil {
		t.Fatal(err)
	}
	e.step(d, "human/fix-waves")
	dir := t.TempDir()
	q := filepath.Join(dir, "q.toml")
	ans := filepath.Join(dir, "ans.md")
	// The options carry the step's actions: a red gate is among the causes,
	// so wave comes first and abandon second (D17).
	if err := os.WriteFile(q, []byte(actionQuestion("fix-waves", graph.ActionWave, graph.ActionAbandon)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ans, []byte("+++\nchoice = 1\n+++\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Ask(context.Background(), e.root, q, AskOpts{Step: "human/fix-waves"}, stageAt(at+3)); err != nil {
		t.Fatal(err)
	}
	if err := Done(context.Background(), e.root, "human/fix-waves", model.StatusAnswered, DoneOpts{ReportFile: ans}, stageAt(at+4)); err != nil {
		t.Fatal(err)
	}
	at = e.fixWave(at+5, "final/fix-1", "b.txt", "retry\n", writerDone)
	at = e.finalReviews(at, reviewPass)
	// The retry ended done after the refactor's second attempt passed: the
	// refactor is not issued a third time (R11).
	if n := e.refactorAttempts(); n != 2 {
		t.Errorf("final/refactor attempt %d after the retried wave, want 2", n)
	}
	e.assertCommitted(at, "b.txt")
	if n := waveCommits(e); n != 2 {
		t.Errorf("%d wave commits, want 2", n)
	}
}

// finalMinors is a final review that passes with two minors, F-1 and F-2.
const finalMinors = "status = \"pass-minor\"\n\n[[finding]]\nid = \"F-1\"\nseverity = \"minor\"\npath = \"a.txt\"\nsummary = \"small\"\n\n" +
	"[[finding]]\nid = \"F-2\"\nseverity = \"minor\"\npath = \"a.txt\"\nsummary = \"also small\"\n"

// TestAcceptedMinorsFinishMerged drives the pilot run's end (R7, R8): the
// final review passes with open minors, a fix wave edits nothing, so no
// review runs again. The run asks human/fix-waves at once, the accept marks
// every open finding accepted, and finish merged succeeds.
func TestAcceptedMinorsFinishMerged(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	at := e.finalReviews(1, finalMinors)
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		t.Fatal(err)
	}
	e.reportFor(e.step(d, "final/fix-1"), writerDone)
	if err := Done(context.Background(), e.root, "final/fix-1", "", DoneOpts{}, stageAt(at+1)); err != nil {
		t.Fatal(err)
	}
	d, err = Next(context.Background(), e.root, stageAt(at+2))
	if err != nil {
		t.Fatal(err)
	}
	if s := e.step(d, graph.HumanFixWavesStep); !strings.Contains(s.Reason, "final/fix-1 changed no open finding") {
		t.Errorf("human/fix-waves reason = %q", s.Reason)
	}
	// Option 2 of the engine question is stop: accept and finish.
	if err := e.answerFixWaves(at+3, "choice = 2\naccept = true\n"); err != nil {
		t.Fatal(err)
	}
	_, rs := e.rs()
	for _, f := range rs.Findings {
		if f.State != state.FindingAccepted {
			t.Errorf("finding %s is %s, want accepted", f.ID, f.State)
		}
	}
	for _, id := range []string{"final/review/F-1", "final/review/F-2"} {
		if !e.hasLedger(state.KindAccepted, id) {
			t.Errorf("no accepted ledger line for %s", id)
		}
	}
	// The no-edit wave still has its commit step; then the run finishes.
	for i := 0; i < 4; i++ {
		d, err = Next(context.Background(), e.root, stageAt(at+4+i))
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(e.ids(d), graph.StepFinish) {
			break
		}
	}
	e.step(d, graph.StepFinish)
	if err := Done(context.Background(), e.root, graph.StepFinish, model.StatusMerged, DoneOpts{}, stageAt(at+9)); err != nil {
		t.Fatalf("finish merged after accept: %v", err)
	}
}

// TestAskFixWavesReserved (review F-4): the pilot's controller asked
// human/fix-waves itself while the run was finishing, so the accept marked
// no finding. Ask refuses that id unless the engine raised the step.
func TestAskFixWavesReserved(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	q := e.write("fix-waves.toml", validQuestion("fix-waves"))
	_, err := Ask(context.Background(), e.root, q, AskOpts{}, stageAt(1))
	if err == nil || !strings.Contains(err.Error(), `question id "fix-waves" is reserved`) {
		t.Fatalf("ask fix-waves = %v, want reserved", err)
	}
	if _, rs := e.rs(); rs.Steps[graph.HumanFixWavesStep] != nil {
		t.Errorf("refused ask wrote %+v", rs.Steps[graph.HumanFixWavesStep])
	}
}
