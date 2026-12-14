package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// The crash-replay tests (S17.8): a pass that crashes after its effects and
// before its save, followed by a normal pass, ends in the same state, ledger,
// plan copies and renamed files as one normal pass on a copy of the run.

// crashPass runs one locked pass at the clock of at that crashes right after
// a Decide call's effects, checks that it saved no move of Chart.Pass, then
// runs the normal pass at the same clock and returns its decision.
func crashPass(t *testing.T, e *env, at Options) graph.Decision {
	t.Helper()
	ctx := context.Background()
	_, before := e.rs()
	crash := at
	crash.crashAfterEffects = true
	if _, err := Next(ctx, e.root, crash); !errors.Is(err, errCrashAfterEffects) {
		t.Fatalf("crashed pass: err = %v, want the crash after effects", err)
	}
	if _, rs := e.rs(); before.Chart != nil && rs.Chart.Pass != before.Chart.Pass {
		t.Fatalf("crashed pass moved Chart.Pass: %d, want %d", rs.Chart.Pass, before.Chart.Pass)
	}
	d, err := Next(ctx, e.root, at)
	if err != nil {
		t.Fatalf("pass after the crash: %v", err)
	}
	return d
}

// cloneEnv copies the repository and its run to a new root: the run without
// the crash.
func cloneEnv(t *testing.T, e *env) *env {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-a", e.root+"/.", root).CombinedOutput(); err != nil {
		t.Fatalf("copy run: %v\n%s", err, out)
	}
	// The run's files hold absolute paths (the plan, briefs, packages): point
	// them at the copy.
	err = filepath.WalkDir(filepath.Join(root, ".spindle"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if nb := strings.ReplaceAll(string(b), e.root, root); nb != string(b) {
			return os.WriteFile(path, []byte(nb), 0o644)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &env{t: t, root: root, clock: e.clock}
	t.Cleanup(func() { c.stopJobs() })
	return c
}

// crashSnap is what a replayed pass must reproduce: the saved run, the
// ledger, every file of the run directory (plan copies, briefs, reports,
// questions and renamed files), the live plan and the committed tree. Paths
// are relative to the root, so two copies of a run compare equal.
type crashSnap struct {
	RS     state.RunState
	State  string
	Ledger []string
	Events []state.LedgerEvent
	Keys   []string
	Files  map[string]string
}

var tickRE = regexp.MustCompile(`(T\d{2}:\d{2}:\d{2})\.\d+Z`)

func takeCrashSnap(t *testing.T, e *env) crashSnap {
	t.Helper()
	// Commit hashes hold git's wall-clock dates, so each copy has its own;
	// they are named by their place in the log. Stamps on the fixed test
	// clock are its time plus ordering ticks, and a replay that skips work
	// the crashed pass finished (a commit) takes fewer ticks; the ticks are
	// dropped.
	commits := strings.Fields(e.git("log", "--format=%H"))
	norm := func(s string) string {
		s = strings.ReplaceAll(s, e.root, "<root>")
		for i, h := range commits {
			s = strings.ReplaceAll(s, h, fmt.Sprintf("<commit %d>", i))
			s = strings.ReplaceAll(s, h[:7], fmt.Sprintf("<commit %d>", i))
		}
		return tickRE.ReplaceAllString(s, "$1Z")
	}
	st, rs := e.rs()
	rs.Version = 0
	b, err := json.MarshalIndent(rs, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	s := crashSnap{RS: *rs, State: norm(string(b)), Files: map[string]string{}}
	evs, err := st.ReadLedger()
	if err != nil {
		t.Fatal(err)
	}
	s.Events = evs
	for _, ev := range evs {
		line, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		s.Ledger = append(s.Ledger, norm(string(line)))
		if ev.Key != "" {
			s.Keys = append(s.Keys, ev.Key)
		}
	}
	live, _ := os.ReadFile(rs.PlanPath)
	s.Files["live plan"] = string(live)
	s.Files["HEAD tree"] = e.git("rev-parse", "HEAD^{tree}")
	s.Files["commits"] = e.git("log", "--format=%s")
	err = filepath.WalkDir(st.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "jobs" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".lock") || d.Name() == "state.json" || d.Name() == "ledger.jsonl" {
			return nil
		}
		c, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(st.Dir, path)
		s.Files[rel] = norm(string(c))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// replayMatches copies the run, runs crashPass on e and one normal pass on
// the copy, both at the clock of at, and checks that the two runs are equal
// and that no keyed ledger line is written twice. It returns e's decision and
// snapshot.
func replayMatches(t *testing.T, e *env, at Options) (graph.Decision, crashSnap) {
	t.Helper()
	twin := cloneEnv(t, e)
	d := crashPass(t, e, at)
	want, err := Next(context.Background(), twin.root, at)
	if err != nil {
		t.Fatalf("pass without the crash: %v", err)
	}
	if !reflect.DeepEqual(e.ids(d), twin.ids(want)) {
		t.Errorf("ready after the crash = %v, without the crash %v", e.ids(d), twin.ids(want))
	}
	got, ref := takeCrashSnap(t, e), takeCrashSnap(t, twin)
	if got.State != ref.State {
		t.Errorf("state.json differs:\nafter the crash:\n%s\nwithout:\n%s", got.State, ref.State)
	}
	if !reflect.DeepEqual(got.Ledger, ref.Ledger) {
		t.Errorf("ledger differs:\nafter the crash:\n%s\nwithout:\n%s", strings.Join(got.Ledger, "\n"), strings.Join(ref.Ledger, "\n"))
	}
	for k, v := range ref.Files {
		if g, ok := got.Files[k]; !ok {
			t.Errorf("file %s missing after the crash", k)
		} else if g != v {
			t.Errorf("file %s = %q after the crash, want %q", k, g, v)
		}
	}
	for k := range got.Files {
		if _, ok := ref.Files[k]; !ok {
			t.Errorf("file %s only after the crash", k)
		}
	}
	seen := map[string]bool{}
	for _, k := range got.Keys {
		if seen[k] {
			t.Errorf("keyed ledger line %s written twice", k)
		}
		seen[k] = true
	}
	return d, got
}

// crashLines counts the ledger lines of kind whose text contains substr.
func crashLines(s crashSnap, kind, substr string) int {
	n := 0
	for _, ev := range s.Events {
		if ev.Kind == kind && strings.Contains(ev.Text, substr) {
			n++
		}
	}
	return n
}

// A live plan edit is adopted: version 2, its plan copy and one drift line.
func TestCrashReplayAdopt(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.write("plan.md", planText("feat", "demo", three("")...)+"\nA live edit.\n")
	_, s := replayMatches(t, e, e.opts())
	if s.RS.PlanVersion != 2 || !strings.Contains(s.Files["plans/plan-2.md"], "A live edit.") {
		t.Fatalf("plan version %d, copy %q", s.RS.PlanVersion, s.Files["plans/plan-2.md"])
	}
	if n := crashLines(s, state.KindPlanDrift, "now version 2"); n != 1 {
		t.Fatalf("%d drift lines, want 1", n)
	}
}

// A running human/stuck clears once another step is ready: the record is
// archived and stuck cleared is written once.
func TestCrashReplayStuckClear(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		i := slices.Index(rs.Chart.Config, "liveness.ok")
		if i < 0 {
			return fmt.Errorf("no liveness.ok in %v", rs.Chart.Config)
		}
		rs.Chart.Config[i] = "liveness.stuck"
		rs.Steps[graph.HumanStuckStep] = &state.StepRecord{ID: graph.HumanStuckStep, Kind: model.StepKindHuman,
			State: state.StepRunning, Attempt: 1, Reason: "nothing to do", Started: e.clock}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, s := replayMatches(t, e, e.opts())
	if r := s.RS.Steps[graph.HumanStuckStep]; r != nil {
		t.Fatalf("human/stuck kept: %+v", r)
	}
	if n := crashLines(s, state.KindNote, "stuck cleared"); n != 1 {
		t.Fatalf("%d stuck cleared lines, want 1", n)
	}
	e.step(d, "task-1/implement")
}

// gateRun is the sequential-final-checks stall with one always gate and the
// given extra config.
func gateRun(t *testing.T, extra string) *env {
	t.Helper()
	e := loadStall(t, "sequential-final-checks")
	e.write("spindle.toml", "[gates]\nalways = [{ name = \"lint\", cmd = \"true\" }]\n"+extra)
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "gate")
	return e
}

// gateFails passes the final reviews from stage at, asks the gate and
// records it failed. It returns the next free stage.
func (e *env) gateFails(at int) int {
	e.t.Helper()
	at = e.finalReviews(at, reviewPass)
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		e.t.Fatal(err)
	}
	e.step(d, "gate/lint")
	e.gateResult(at+1, model.StatusFail)
	return at + 2
}

// A failed gate starts a fix wave: its record lands once.
func TestCrashReplayWave(t *testing.T) {
	e := gateRun(t, "")
	at := e.gateFails(1)
	d, s := replayMatches(t, e, stageAt(at))
	e.step(d, "final/fix-1")
	if len(s.RS.Waves) != 1 || s.RS.Waves[0].N != 1 || len(s.RS.Waves[0].Inputs) != 1 || !strings.HasPrefix(s.RS.Waves[0].Inputs[0], "gate/lint@") {
		t.Fatalf("waves = %+v, want wave 1 with the red gate", s.RS.Waves)
	}
}

// At the ceiling a failed gate escalates: the engine question of
// human/fix-waves is written once and bound to the record.
func TestCrashReplayQuestion(t *testing.T) {
	e := gateRun(t, "\n[thresholds]\nfix_wave_ceiling = 1\n")
	at := e.gateFails(1)
	at = e.fixWave(at, "final/fix-1", "a.txt", "fix1\n", writerDone)
	at = e.gateFails(at)
	d, s := replayMatches(t, e, stageAt(at))
	e.step(d, graph.HumanFixWavesStep)
	r := s.RS.Steps[graph.HumanFixWavesStep]
	if r == nil || r.Question == "" {
		t.Fatalf("human/fix-waves record = %+v, want its engine question", r)
	}
	rel, _ := filepath.Rel(e.rsStore().Dir, r.Question)
	if !strings.Contains(s.Files[rel], "The final fix waves did not converge.") {
		t.Fatalf("question %s = %q", rel, s.Files[rel])
	}
}

// A structural edit after a finished two-attempt review starts a new
// episode: the finished record is removed and every attempt's files get the
// finished episode's suffix.
func TestCrashReplayEpisodeRename(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	pr := graph.PlanReviewStep
	st, rs := e.rs()
	ep := rs.Chart.Review.Episode
	if err := os.WriteFile(st.BriefPath(pr, 2), []byte("brief 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.ReportPath(pr, 2), []byte("+++\nstatus = \"pass\"\n+++\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(rs *state.RunState) error {
		rs.Steps[pr].Attempt = 2
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.write("plan.md", planText("feat", "demo", append(three(""), tk{"3", "More", files("c.txt"), "test = \"true\"\nrisk = []\n"})...))
	d, s := replayMatches(t, e, e.opts())
	e.step(d, pr)
	if r := s.RS.Steps[pr]; r == nil || r.Attempt != 1 || r.State != state.StepRunning {
		t.Fatalf("plan-review record = %+v, want a new running attempt 1", r)
	}
	for _, dir := range []string{"briefs", "reports"} {
		for _, name := range []string{fmt.Sprintf("plan-review__e%d.md", ep), fmt.Sprintf("plan-review__a2__e%d.md", ep)} {
			if _, ok := s.Files[dir+"/"+name]; !ok {
				t.Errorf("%s/%s missing", dir, name)
			}
		}
		if _, ok := s.Files[dir+"/plan-review__a2.md"]; ok {
			t.Errorf("%s/plan-review__a2.md not renamed", dir)
		}
	}
	if _, ok := s.Files["reports/plan-review.md"]; ok {
		t.Error("reports/plan-review.md not renamed")
	}
}

// done's chart pass moves Chart.Pass on, so the lines of the next pass are
// keyed under the new Pass and none is skipped as already written.
func TestCrashReplayDonePass(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s1 := e.step(d, "task-1/implement")
	e.write("a.txt", "one\n")
	e.reportFor(s1, writerDone)
	// A plan edit makes done's chart pass adopt and write keyed lines.
	editPlan(t, e)
	_, before := e.rs()
	p0 := before.Chart.Pass
	n0 := len(e.ledger())
	e.mustDone("task-1/implement", "", DoneOpts{})
	_, rs := e.rs()
	if rs.Chart.Pass != p0+1 {
		t.Fatalf("Pass after done = %d, want %d", rs.Chart.Pass, p0+1)
	}
	doneKeyed := 0
	for _, ev := range e.ledger()[n0:] {
		if ev.Key != "" {
			doneKeyed++
			if !strings.HasPrefix(ev.Key, fmt.Sprintf("%d/", p0)) {
				t.Errorf("done's line %+v not keyed under Pass %d", ev, p0)
			}
		}
	}
	if doneKeyed == 0 {
		t.Fatal("done's chart pass wrote no keyed line")
	}
	o := e.opts()
	o.testEffects = func(i int) []graph.RunEffect {
		if i > 0 {
			return nil
		}
		var effs []graph.RunEffect
		for j := 0; j < doneKeyed+1; j++ {
			effs = append(effs, graph.RunEffect{Kind: graph.RunEffectLedger,
				Event: state.LedgerEvent{Kind: state.KindNote, Text: fmt.Sprintf("after done %d", j)}})
		}
		return effs
	}
	if _, err := Next(context.Background(), e.root, o); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	found := 0
	for _, ev := range e.ledger() {
		if ev.Key != "" {
			if seen[ev.Key] {
				t.Errorf("key %s used twice", ev.Key)
			}
			seen[ev.Key] = true
		}
		if strings.HasPrefix(ev.Text, "after done ") {
			found++
			if !strings.HasPrefix(ev.Key, fmt.Sprintf("%d/", p0+1)) {
				t.Errorf("line %q keyed %s, want under Pass %d", ev.Text, ev.Key, p0+1)
			}
		}
	}
	if found != doneKeyed+1 {
		t.Fatalf("%d of the next pass's %d lines written", found, doneKeyed+1)
	}
}
