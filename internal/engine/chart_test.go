package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/ask"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// effFx is a started plan run with a stored chart, opened as locked passes
// that share one clock, so two passes stamp the same times. The fixture keeps
// the chart and its Pass that startPlan's passes stored, since Decide writes
// keyed phase lines (S17.8): tests expect keys and Pass relative to it.
type effFx struct {
	e *env
	o Options
}

func newEffFx(t *testing.T) *effFx {
	t.Helper()
	e := newEnv(t)
	e.startPlan(three("")...)
	f := &effFx{e: e, o: e.opts()}
	f.edit(func(p *pass) {
		if p.rs.Chart == nil {
			p.rs.Chart = &state.ChartState{}
		}
	})
	return f
}

func (f *effFx) open() *pass {
	f.e.t.Helper()
	p, err := openPass(context.Background(), f.e.root, f.o, true)
	if err != nil {
		f.e.t.Fatal(err)
	}
	f.e.t.Cleanup(p.close)
	return p
}

// pass0 is the stored chart's Pass: the base of the keys the next pass
// writes.
func (f *effFx) pass0() int64 {
	f.e.t.Helper()
	_, rs := f.e.rs()
	return rs.Chart.Pass
}

// edit changes the saved run.
func (f *effFx) edit(fn func(p *pass)) {
	f.e.t.Helper()
	p := f.open()
	fn(p)
	if err := p.save(); err != nil {
		f.e.t.Fatal(err)
	}
	p.close()
}

// effSnap is what an effect may change: the in-memory run, the run
// directory's files, the live plan, HEAD and the ledger.
type effSnap struct {
	State  string
	Files  map[string]string
	Ledger []state.LedgerEvent
}

func (f *effFx) snap(p *pass) effSnap {
	f.e.t.Helper()
	b, err := json.Marshal(p.rs)
	if err != nil {
		f.e.t.Fatal(err)
	}
	files := map[string]string{"HEAD": f.e.git("rev-parse", "HEAD")}
	live, _ := os.ReadFile(p.rs.PlanPath)
	files["live plan"] = string(live)
	err = filepath.WalkDir(p.store.Dir, func(path string, d fs.DirEntry, err error) error {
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
		rel, _ := filepath.Rel(p.store.Dir, path)
		files[rel] = string(c)
		return nil
	})
	if err != nil {
		f.e.t.Fatal(err)
	}
	evs, err := p.store.ReadLedger()
	if err != nil {
		f.e.t.Fatal(err)
	}
	return effSnap{State: string(b), Files: files, Ledger: evs}
}

func diffSnap(a, b effSnap) string {
	var out []string
	if a.State != b.State {
		out = append(out, "state:\n"+a.State+"\n"+b.State)
	}
	for k, v := range a.Files {
		if b.Files[k] != v {
			out = append(out, fmt.Sprintf("file %s: %q vs %q", k, v, b.Files[k]))
		}
	}
	for k := range b.Files {
		if _, ok := a.Files[k]; !ok {
			out = append(out, "file only in second: "+k)
		}
	}
	if !reflect.DeepEqual(a.Ledger, b.Ledger) {
		out = append(out, fmt.Sprintf("ledger:\n%+v\n%+v", a.Ledger, b.Ledger))
	}
	return strings.Join(out, "\n")
}

// runIdempotent runs effs in one pass and returns the snapshots before and
// after. With again it runs them a second time in that pass, which must
// change nothing. Then, as after a crash before the save, a new pass runs
// them again on the saved run: it must end in the same state, files and
// ledger.
func (f *effFx) runIdempotent(t *testing.T, effs []graph.RunEffect, again bool) (before, after effSnap) {
	t.Helper()
	p := f.open()
	before = f.snap(p)
	if err := p.runEffects(effs); err != nil {
		t.Fatal(err)
	}
	after = f.snap(p)
	if d := diffSnap(before, after); d == "" {
		t.Fatal("effects changed nothing")
	}
	if again {
		if err := p.runEffects(effs); err != nil {
			t.Fatalf("second run: %v", err)
		}
		if d := diffSnap(after, f.snap(p)); d != "" {
			t.Fatalf("twice differs from once:\n%s", d)
		}
	}
	p.close()
	p2 := f.open()
	if err := p2.runEffects(effs); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if d := diffSnap(after, f.snap(p2)); d != "" {
		t.Fatalf("replay differs:\n%s", d)
	}
	p2.close()
	return before, after
}

func (f *effFx) writeFile(path, content string) {
	f.e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.e.t.Fatal(err)
	}
}

func lastLedger(evs []state.LedgerEvent, kind string) *state.LedgerEvent {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == kind {
			return &evs[i]
		}
	}
	return nil
}

func TestRunEffectsIdempotent(t *testing.T) {
	pr := graph.PlanReviewStep
	t.Run("ledger", func(t *testing.T) {
		f := newEffFx(t)
		want := fmt.Sprintf("%d/1", f.pass0())
		_, after := f.runIdempotent(t, []graph.RunEffect{{Kind: graph.RunEffectLedger, Step: "x",
			Event: state.LedgerEvent{Kind: state.KindNote, Step: "x", Text: "keyed line"}}}, false)
		ev := after.Ledger[len(after.Ledger)-1]
		if ev.Text != "keyed line" || ev.Key != want {
			t.Fatalf("ledger line = %+v, want key %s", ev, want)
		}
	})
	t.Run("archive-rename-stale", func(t *testing.T) {
		f := newEffFx(t)
		f.edit(func(p *pass) {
			p.rs.Steps[pr] = &state.StepRecord{ID: pr, Kind: model.StepKindAgent, State: state.StepRunning, Attempt: 2}
			ch := graph.ChaseStep(pr)
			p.rs.Steps[ch] = &state.StepRecord{ID: ch, Kind: model.StepKindAgent, State: state.StepRunning, Attempt: 1}
			f.writeFile(p.store.BriefPath(pr, 1), "brief 1")
			f.writeFile(p.store.BriefPath(pr, 2), "brief 2")
			f.writeFile(p.store.ReportPath(pr, 1), "report 1")
			f.writeFile(p.store.ProposedPlanPath(pr, 2), "proposal 2")
		})
		_, after := f.runIdempotent(t, []graph.RunEffect{{Kind: graph.RunEffectArchiveStep, Step: pr, Rename: true, Stale: true, Suffix: "__e1i1"}}, true)
		want := map[string]string{
			"briefs/plan-review__e1i1.md":     "brief 1",
			"briefs/plan-review__a2__e1i1.md": "brief 2",
			"reports/plan-review__e1i1.md":    "report 1",
			// D33: the proposal goes with the attempt's files.
			"steps/plan-review__a2/plan.proposed__e1i1.md": "proposal 2",
		}
		for k, v := range want {
			if after.Files[k] != v {
				t.Errorf("%s = %q, want %q", k, after.Files[k], v)
			}
		}
		for _, k := range []string{"briefs/plan-review.md", "briefs/plan-review__a2.md", "reports/plan-review.md", "steps/plan-review__a2/plan.proposed.md"} {
			if _, ok := after.Files[k]; ok {
				t.Errorf("%s still exists", k)
			}
		}
		var rs state.RunState
		if err := json.Unmarshal([]byte(after.State), &rs); err != nil {
			t.Fatal(err)
		}
		if !rs.StalePlanReview || rs.Steps[pr] != nil || rs.Steps[graph.ChaseStep(pr)] != nil {
			t.Fatalf("stale=%v live=%v chase=%v", rs.StalePlanReview, rs.Steps[pr], rs.Steps[graph.ChaseStep(pr)])
		}
		if ev := lastLedger(after.Ledger, state.KindNote); ev == nil || !strings.Contains(ev.Text, "chase ended") || ev.Key == "" {
			t.Fatalf("chase note = %+v, want a keyed chase-end note", ev)
		}
	})
	t.Run("archive-remove", func(t *testing.T) {
		f := newEffFx(t)
		_, after := f.runIdempotent(t, []graph.RunEffect{{Kind: graph.RunEffectArchiveStep, Step: "size-check", Remove: true}}, true)
		var rs state.RunState
		if err := json.Unmarshal([]byte(after.State), &rs); err != nil {
			t.Fatal(err)
		}
		for k := range rs.Steps {
			if strings.HasPrefix(k, "size-check") {
				t.Fatalf("record %s kept", k)
			}
		}
	})
	t.Run("question", func(t *testing.T) {
		f := newEffFx(t)
		step := graph.HumanFixWavesStep
		f.edit(func(p *pass) {
			p.rs.Steps[step] = &state.StepRecord{ID: step, Kind: model.StepKindHuman, State: state.StepRunning, Attempt: 2}
		})
		_, after := f.runIdempotent(t, []graph.RunEffect{{Kind: graph.RunEffectWriteQuestion, Step: step,
			Question: graph.FixWavesActions(true)}}, true)
		path := f.e.rsStore().QuestionPath(state.FileName(step, 2))
		q, err := ask.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if errs := ask.Validate(q); len(errs) > 0 {
			t.Fatalf("engine question invalid: %v", errs)
		}
		if got := q.Actions(); !slices.Equal(got, []string{graph.ActionWave, graph.ActionAbandon}) {
			t.Fatalf("actions = %v", got)
		}
		var rs state.RunState
		if err := json.Unmarshal([]byte(after.State), &rs); err != nil {
			t.Fatal(err)
		}
		if rs.Steps[step].Question != path {
			t.Fatalf("record question = %q, want %q", rs.Steps[step].Question, path)
		}
	})
	t.Run("retry-plan-commit", func(t *testing.T) {
		f := newEffFx(t)
		f.edit(func(p *pass) { p.rs.AutoFailures = map[string]string{graph.PlanCommitStep: "hook said no"} })
		f.e.write("plan.md", planText("feat", "demo", three("")...)+"\nA plan note.\n")
		before, after := f.runIdempotent(t, []graph.RunEffect{{Kind: graph.RunEffectRetryPlanCommit}}, true)
		if before.Files["HEAD"] == after.Files["HEAD"] {
			t.Fatal("no plan commit")
		}
		if strings.Contains(after.State, "hook said no") {
			t.Fatal("plan-commit failure kept")
		}
		if ev := lastLedger(after.Ledger, state.KindCommit); ev == nil || ev.Key == "" {
			t.Fatalf("commit line = %+v, want keyed", ev)
		}
	})
	t.Run("adopt-live-edit", func(t *testing.T) {
		f := newEffFx(t)
		f.e.write("plan.md", planText("feat", "demo", three("")...)+"\nA live edit.\n")
		h, err := planHash(filepath.Join(f.e.root, "plan.md"))
		if err != nil {
			t.Fatal(err)
		}
		_, after := f.runIdempotent(t, []graph.RunEffect{{Kind: graph.RunEffectAdoptPlan, Hash: h}}, true)
		var rs state.RunState
		if err := json.Unmarshal([]byte(after.State), &rs); err != nil {
			t.Fatal(err)
		}
		if rs.PlanHash != h || rs.PlanVersion != 2 || !strings.Contains(after.Files["plans/plan-2.md"], "A live edit.") {
			t.Fatalf("hash=%v version=%d", rs.PlanHash == h, rs.PlanVersion)
		}
		if ev := lastLedger(after.Ledger, state.KindPlanDrift); ev == nil || ev.Text != "plan changed; now version 2" || ev.Key == "" {
			t.Fatalf("drift line = %+v", ev)
		}
	})
}

func TestRunEffectsProposedDropsLiveEdit(t *testing.T) {
	f := newEffFx(t)
	pr := graph.PlanReviewStep
	liveText := planText("feat", "demo", three("")...) + "\nA live edit.\n"
	propText := planText("feat", "demo", three("")...) + "\nThe proposed fix.\n"
	f.e.write("plan.md", liveText)
	prop := f.e.rsStore().ProposedPlanPath(pr, 1)
	f.writeFile(prop, propText)
	_, after := f.runIdempotent(t, []graph.RunEffect{{Kind: graph.RunEffectAdoptPlan, Step: pr, Proposed: prop}}, true)
	if after.Files["live plan"] != propText {
		t.Fatalf("live plan = %q, want the proposed plan", after.Files["live plan"])
	}
	if after.Files["plans/plan-2.dropped.md"] != liveText {
		t.Fatalf("dropped copy = %q, want the live edit", after.Files["plans/plan-2.dropped.md"])
	}
	if after.Files["plans/plan-2.md"] != propText {
		t.Fatalf("plan copy = %q, want the proposed plan", after.Files["plans/plan-2.md"])
	}
	ruling := lastLedger(after.Ledger, state.KindRuling)
	if ruling == nil || ruling.Text != "live edit replaced by the proposed plan of plan-review" || ruling.Key == "" {
		t.Fatalf("ruling = %+v", ruling)
	}
	if ev := lastLedger(after.Ledger, state.KindReplan); ev == nil || ev.Text != "plan review fixes" || ev.Key == "" {
		t.Fatalf("replan line = %+v", ev)
	}
}

func TestRunEffectsLedgerKeysAcrossDecides(t *testing.T) {
	f := newEffFx(t)
	line := func(text string) graph.RunEffect {
		return graph.RunEffect{Kind: graph.RunEffectLedger, Event: state.LedgerEvent{Kind: state.KindNote, Text: text}}
	}
	keysOf := func(p *pass) map[string]string {
		evs, err := p.store.ReadLedger()
		if err != nil {
			t.Fatal(err)
		}
		// Only the test's own lines: the chart's passes key theirs too.
		out := map[string]string{}
		for _, ev := range evs {
			if ev.Key != "" && slices.Contains([]string{"a", "b", "c", "d"}, ev.Text) {
				out[ev.Text] = ev.Key
			}
		}
		return out
	}
	decides := [][]graph.RunEffect{
		{line("a"), line("b")},
		{{Kind: graph.RunEffectArchiveStep, Step: "no-such-step"}, line("c")},
	}
	p := f.open()
	base := p.rs.Chart.Pass
	for _, effs := range decides {
		if err := p.runEffects(effs); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{
		"a": fmt.Sprintf("%d/1", base),
		"b": fmt.Sprintf("%d/2", base),
		"c": fmt.Sprintf("%d/4", base), // the archive reserved slot 3
	}
	if got := keysOf(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	n := len(f.snap(p).Ledger)
	p.close()

	// A replayed pass gets the same keys: nothing is appended.
	p2 := f.open()
	for _, effs := range decides {
		if err := p2.runEffects(effs); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(f.snap(p2).Ledger); got != n {
		t.Fatalf("replay appended %d lines", got-n)
	}
	// A save moves Pass on, and the count starts again.
	if err := p2.save(); err != nil {
		t.Fatal(err)
	}
	if err := p2.runEffects([]graph.RunEffect{line("d")}); err != nil {
		t.Fatal(err)
	}
	if got := keysOf(p2)["d"]; got != fmt.Sprintf("%d/1", base+1) {
		t.Fatalf("key after save = %s, want %d/1", got, base+1)
	}
	p2.close()
}

func TestRunEffectsRenameEveryAttempt(t *testing.T) {
	f := newEffFx(t)
	pr := graph.PlanReviewStep
	// attempts writes the brief and report of attempts 1..n and leaves a
	// live plan-review record of attempt n in state st.
	attempts := func(tag string, n int, st state.StepState) {
		f.edit(func(p *pass) {
			for a := 1; a <= n; a++ {
				f.writeFile(p.store.BriefPath(pr, a), fmt.Sprintf("brief %s a%d", tag, a))
				f.writeFile(p.store.ReportPath(pr, a), fmt.Sprintf("report %s a%d", tag, a))
				f.writeFile(p.store.ProposedPlanPath(pr, a), fmt.Sprintf("proposal %s a%d", tag, a))
			}
			p.rs.Steps[pr] = &state.StepRecord{ID: pr, Kind: model.StepKindAgent, State: st, Attempt: n}
		})
	}
	// archive renames to the suffix the emitting action computed (D33).
	archive := func(suffix string, stale bool) {
		p := f.open()
		if err := p.runEffects([]graph.RunEffect{{Kind: graph.RunEffectArchiveStep, Step: pr, Rename: true, Stale: stale, Suffix: suffix}}); err != nil {
			t.Fatal(err)
		}
		if err := p.save(); err != nil {
			t.Fatal(err)
		}
		p.close()
	}
	// Two episodes, each a fixed review and its re-review.
	attempts("e1", 2, state.StepDone)
	archive("__e1", false)
	attempts("e2", 2, state.StepDone)
	archive("__e2", false)
	// Episode 3 is interrupted by a replan, resumes with a new attempt 1,
	// and a new episode follows.
	attempts("e3", 1, state.StepRunning)
	archive("__e3i1", true)
	attempts("e3 resumed", 1, state.StepDone)
	archive("__e3", false)

	want := map[string]string{
		"plan-review__e1.md":     "report e1 a1",
		"plan-review__a2__e1.md": "report e1 a2",
		"plan-review__e2.md":     "report e2 a1",
		"plan-review__a2__e2.md": "report e2 a2",
		"plan-review__e3i1.md":   "report e3 a1",
		"plan-review__e3.md":     "report e3 resumed a1",
	}
	dir := filepath.Join(f.e.rsStore().Dir, "reports")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, en := range entries {
		if strings.HasPrefix(en.Name(), "plan-review") {
			b, err := os.ReadFile(filepath.Join(dir, en.Name()))
			if err != nil {
				t.Fatal(err)
			}
			got[en.Name()] = string(b)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reports = %v\nwant %v", got, want)
	}
	// D33: every proposal survives under its episode name, and no plain
	// plan.proposed.md is left for a new episode to mistake for its own.
	st := f.e.rsStore()
	for file, text := range map[string]string{
		filepath.Join(filepath.Dir(st.ProposedPlanPath(pr, 1)), "plan.proposed__e1.md"):   "proposal e1 a1",
		filepath.Join(filepath.Dir(st.ProposedPlanPath(pr, 2)), "plan.proposed__e1.md"):   "proposal e1 a2",
		filepath.Join(filepath.Dir(st.ProposedPlanPath(pr, 1)), "plan.proposed__e2.md"):   "proposal e2 a1",
		filepath.Join(filepath.Dir(st.ProposedPlanPath(pr, 2)), "plan.proposed__e2.md"):   "proposal e2 a2",
		filepath.Join(filepath.Dir(st.ProposedPlanPath(pr, 1)), "plan.proposed__e3i1.md"): "proposal e3 a1",
		filepath.Join(filepath.Dir(st.ProposedPlanPath(pr, 1)), "plan.proposed__e3.md"):   "proposal e3 resumed a1",
	} {
		if b, err := os.ReadFile(file); err != nil || string(b) != text {
			t.Errorf("%s = %q (%v), want %q", file, b, err, text)
		}
	}
	for _, a := range []int{1, 2} {
		if _, err := os.Stat(st.ProposedPlanPath(pr, a)); err == nil {
			t.Errorf("plain proposal of attempt %d left", a)
		}
	}

	// A rename never replaces a file: a target that exists while its source
	// exists too is an error, and both files stay.
	attempts("e3 again", 1, state.StepDone)
	p := f.open()
	if err := p.runEffects([]graph.RunEffect{{Kind: graph.RunEffectArchiveStep, Step: pr, Rename: true, Suffix: "__e3"}}); err == nil {
		t.Fatal("rename over an existing file succeeded")
	}
	p.close()
	for name, text := range map[string]string{"plan-review__e3.md": "report e3 resumed a1", "plan-review.md": "report e3 again a1"} {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != text {
			t.Fatalf("%s = %q, want %q", name, b, text)
		}
	}
}

// effOpts is the fixture's clock with the effect hooks: effs are added to
// the first Decide call of each pass.
func (f *effFx) effOpts(effs []graph.RunEffect, crash bool) Options {
	o := f.o
	o.crashAfterEffects = crash
	o.testEffects = func(i int) []graph.RunEffect {
		if i == 0 {
			return effs
		}
		return nil
	}
	return o
}

// TestRunEffectsReplayThroughRunPass crashes a real pass after its effects
// and replays it with the next pass: the save before Decide must not move
// Chart.Pass, so the replay keys its lines as the crashed pass did. A pass
// moves Pass on at its last save; the test first calls next to settle the
// run, because the planning-exit pass moves Pass twice (S17.8).
func TestRunEffectsReplayThroughRunPass(t *testing.T) {
	f := newEffFx(t)
	effs := []graph.RunEffect{
		{Kind: graph.RunEffectLedger, Event: state.LedgerEvent{Kind: state.KindNote, Text: "line x"}},
		{Kind: graph.RunEffectArchiveStep, Step: "size-check", Remove: true},
		{Kind: graph.RunEffectLedger, Event: state.LedgerEvent{Kind: state.KindNote, Text: "line y"}},
	}
	ctx := context.Background()
	// Settle the run first: the pass that leaves main.planning keys its
	// phase lines after the effects' save, which moves Pass a second time
	// (S17.8).
	f.e.next()
	base := f.pass0()
	if _, err := Next(ctx, f.e.root, f.effOpts(effs, true)); !errors.Is(err, errCrashAfterEffects) {
		t.Fatalf("crashed pass: %v", err)
	}
	if _, rs := f.e.rs(); rs.Chart.Pass != base || rs.Steps["size-check"] == nil {
		t.Fatalf("crashed pass saved: pass %d, size-check %v", rs.Chart.Pass, rs.Steps["size-check"])
	}
	if _, err := Next(ctx, f.e.root, f.effOpts(effs, false)); err != nil {
		t.Fatal(err)
	}
	count := func(text string) (n int, keys []string) {
		for _, ev := range f.e.ledger() {
			if ev.Text == text {
				n++
				keys = append(keys, ev.Key)
			}
		}
		return n, keys
	}
	for _, text := range []string{"line x", "line y"} {
		if n, keys := count(text); n != 1 {
			t.Fatalf("%q written %d times, keys %v", text, n, keys)
		}
	}
	if _, keys := count("line x"); keys[0] != fmt.Sprintf("%d/1", base) {
		t.Fatalf("line x key = %s, want %d/1", keys[0], base)
	}
	if _, rs := f.e.rs(); rs.Chart.Pass != base+1 {
		t.Fatalf("pass after one replayed pass = %d, want %d", rs.Chart.Pass, base+1)
	}
	// The next pass keys under the new Pass.
	if _, err := Next(ctx, f.e.root, f.effOpts(effs[:1], false)); err != nil {
		t.Fatal(err)
	}
	if n, keys := count("line x"); n != 2 || keys[1] != fmt.Sprintf("%d/1", base+1) {
		t.Fatalf("line x after a new pass: %d lines, keys %v", n, keys)
	}
	if _, rs := f.e.rs(); rs.Chart.Pass != base+2 {
		t.Fatalf("pass = %d, want %d", rs.Chart.Pass, base+2)
	}
}

// TestRunEffectsQuestionBindsMarkedRecord writes the engine question before
// the human step runs, as entering final.escalated does: markRunning's save
// points the new record at it, and done accepts the answer.
func TestRunEffectsQuestionBindsMarkedRecord(t *testing.T) {
	f := newEffFx(t)
	step := graph.HumanFixWavesStep
	p := f.open()
	if err := p.runEffects([]graph.RunEffect{{Kind: graph.RunEffectWriteQuestion, Step: step,
		Question: graph.FixWavesActions(false)}}); err != nil {
		t.Fatal(err)
	}
	d := graph.Decision{Ready: []graph.Action{{Step: model.Step{ID: step, Kind: model.StepKindHuman,
		Statuses: []model.Status{model.StatusAnswered}, Reason: "waves stalled"}}}}
	if err := p.markRunning(&d); err != nil {
		t.Fatal(err)
	}
	p.close()
	st, rs := f.e.rs()
	want := st.QuestionPath(state.FileName(step, 1))
	if r := rs.Steps[step]; r == nil || r.Question != want {
		t.Fatalf("record = %+v, want question %s", r, want)
	}
	ans := f.e.write("ans.md", "+++\nchoice = 1\n+++\n")
	f.e.mustDone(step, model.StatusAnswered, DoneOpts{ReportFile: ans})
	if _, rs := f.e.rs(); !strings.HasPrefix(rs.Answers[step], "Run one more fix wave") {
		t.Fatalf("answer = %q", rs.Answers[step])
	}
}

// TestRunEffectsRenameCollisionStuck: a rename onto an existing file stops
// the run at human/stuck with the error, keeps the state of the last save,
// and does not fail next.
func TestRunEffectsRenameCollisionStuck(t *testing.T) {
	f := newEffFx(t)
	pr := graph.PlanReviewStep
	st := f.e.rsStore()
	f.writeFile(st.ReportPath(pr, 1), "the review")
	target := strings.TrimSuffix(st.ReportPath(pr, 1), ".md") + "__e1.md"
	f.writeFile(target, "an older file")
	effs := []graph.RunEffect{
		{Kind: graph.RunEffectLedger, Event: state.LedgerEvent{Kind: state.KindNote, Text: "before the rename"}},
		{Kind: graph.RunEffectArchiveStep, Step: pr, Rename: true, Suffix: "__e1"},
	}
	ctx := context.Background()
	base := f.pass0()
	d, err := Next(ctx, f.e.root, f.effOpts(effs, false))
	if err != nil {
		t.Fatalf("next failed: %v", err)
	}
	if len(d.Ready) != 1 || d.Ready[0].Step.ID != graph.HumanStuckStep || !strings.Contains(d.Ready[0].Step.Reason, "exists") {
		t.Fatalf("decision = %+v, want human/stuck naming the collision", d)
	}
	_, rs := f.e.rs()
	if r := rs.Steps[graph.HumanStuckStep]; r == nil || r.State != state.StepRunning {
		t.Fatalf("human/stuck record = %+v", r)
	}
	if rs.Steps[pr] == nil || rs.Chart.Pass != base {
		t.Fatalf("effects saved: plan-review %v, pass %d", rs.Steps[pr], rs.Chart.Pass)
	}
	for file, text := range map[string]string{st.ReportPath(pr, 1): "the review", target: "an older file"} {
		if b, _ := os.ReadFile(file); string(b) != text {
			t.Fatalf("%s = %q, want %q", file, b, text)
		}
	}
	// The next pass meets the same collision: it waits on the running step.
	d, err = Next(ctx, f.e.root, f.effOpts(effs, false))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Ready) != 0 || !slices.Contains(d.Waiting, graph.HumanStuckStep+": waiting for answer") {
		t.Fatalf("second decision = %+v", d)
	}
	if _, rs := f.e.rs(); rs.Steps[graph.HumanStuckStep].Attempt != 1 {
		t.Fatalf("human/stuck attempt = %d, want 1", rs.Steps[graph.HumanStuckStep].Attempt)
	}
	n := 0
	for _, ev := range f.e.ledger() {
		if ev.Text == "before the rename" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("keyed line before the collision written %d times", n)
	}
}

// TestRunEffectsFactsFillChartInputs: facts fills the plan facts, HEAD's
// commit and the scope tree of each stamped record.
func TestRunEffectsFactsFillChartInputs(t *testing.T) {
	f := newEffFx(t)
	tree, err := gitTree(f.e.root)
	if err != nil {
		t.Fatal(err)
	}
	cc := graph.TaskStep("1", "code-check")
	f.edit(func(p *pass) {
		p.rs.Steps[cc] = &state.StepRecord{ID: cc, Kind: model.StepKindCommand, Task: "1", State: state.StepDone,
			Status: model.StatusPass, Tree: tree, Scope: lit([]string{"a.txt"}), Attempt: 1}
	})
	prop := f.e.rsStore().ProposedPlanPath(graph.PlanReviewStep, 1)
	f.writeFile(prop, planText("feat", "demo", three("")...)+"\nProposed.\n")
	p := f.open()
	in, err := p.facts()
	if err != nil {
		t.Fatal(err)
	}
	if in.Head != f.e.git("rev-parse", "HEAD") {
		t.Fatalf("head = %q", in.Head)
	}
	pf := in.PlanFacts
	if pf.LiveHash != p.rs.PlanHash || pf.Live == nil || len(pf.LiveErrs) > 0 {
		t.Fatalf("live facts = %q %v %v", pf.LiveHash, pf.Live != nil, pf.LiveErrs)
	}
	if pf.ProposedPath != prop || pf.ProposedHash == "" || pf.ProposedHash == pf.LiveHash || pf.Proposed == nil || len(pf.ProposedErrs) > 0 {
		t.Fatalf("proposed facts = %+v", pf)
	}
	got := in.ScopeTrees[cc]
	if got == "" || got == tree {
		t.Fatalf("scope tree = %q (tree %s)", got, tree)
	}
	scope := p.stampScope(lit([]string{"a.txt"}))
	// A change outside the scope keeps the scope tree; one inside changes it.
	f.e.write("b.txt", "other\n")
	outside, _ := gitTree(f.e.root)
	if v, err := p.scopeTree(outside, scope); err != nil || v != got {
		t.Fatalf("outside change: %q %v, want %q", v, err, got)
	}
	f.e.write("a.txt", "inside\n")
	inside, _ := gitTree(f.e.root)
	if v, err := p.scopeTree(inside, scope); err != nil || v == got {
		t.Fatalf("inside change kept the scope tree: %v", err)
	}
	p.close()
}

// TestRunEffectsAdoptNotesKeyed: an adoption whose orphan and narrowing
// pass writes several notes keys each one, so a replay writes none again.
func TestRunEffectsAdoptNotesKeyed(t *testing.T) {
	f := newEffFx(t)
	tree, err := gitTree(f.e.root)
	if err != nil {
		t.Fatal(err)
	}
	f.edit(func(p *pass) {
		p.rs.Items["1"] = &state.ItemState{Tier: 1, BaseTree: tree, Kept: []string{"x.txt", "y.txt"}}
	})
	f.e.write("plan.md", planText("feat", "demo",
		tk{"1", "One", files("a.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "Two", files("b.txt", "x.txt", "y.txt"), "test = \"true\"\nrisk = []\n"}))
	h, err := planHash(filepath.Join(f.e.root, "plan.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after := f.runIdempotent(t, []graph.RunEffect{{Kind: graph.RunEffectAdoptPlan, Hash: h}}, true)
	keys := map[string]bool{}
	for _, ev := range after.Ledger {
		if strings.Contains(ev.Text, "no longer keeps") {
			if ev.Key == "" || keys[ev.Key] {
				t.Fatalf("note %q has key %q (seen %v)", ev.Text, ev.Key, keys)
			}
			keys[ev.Key] = true
		}
	}
	if len(keys) != 2 {
		t.Fatalf("keyed narrowing notes = %v, want 2", keys)
	}
}

// TestRunEffectsRenameKeepsEpisodeNumber: a plan edit that starts a new
// review episode renames the finished episode's files to that episode's own
// number (D33), not to the number of the episode that starts.
func TestRunEffectsRenameKeepsEpisodeNumber(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	st := e.rsStore()
	pr := graph.PlanReviewStep
	renamed := func(path string, ep int) string {
		return strings.TrimSuffix(path, ".md") + fmt.Sprintf("__e%d.md", ep)
	}
	report1, err := os.ReadFile(st.ReportPath(pr, 1))
	if err != nil {
		t.Fatal(err)
	}
	// edit adds a task, a structural change that starts a new episode.
	edit := func(id string) {
		tasks := append(three(""), tk{id, "More", files(id + ".txt"), "test = \"true\"\nrisk = []\n"})
		e.write("plan.md", planText("feat", "demo", tasks...))
	}

	edit("3")
	d := e.next()
	e.step(d, pr)
	for _, path := range []string{st.BriefPath(pr, 1), st.ReportPath(pr, 1)} {
		if _, err := os.Stat(renamed(path, 1)); err != nil {
			t.Errorf("episode 1 file not renamed to __e1: %v", err)
		}
		if _, err := os.Stat(renamed(path, 2)); err == nil {
			t.Errorf("episode 1 file renamed to __e2: %s", renamed(path, 2))
		}
	}
	if b, _ := os.ReadFile(renamed(st.ReportPath(pr, 1), 1)); string(b) != string(report1) {
		t.Errorf("__e1 report = %q, want episode 1's report", b)
	}

	// Episode 2 passes; a third episode renames its files to __e2.
	e.agentDone(d, pr, reviewPass)
	e.next()
	edit("4")
	d = e.next()
	e.step(d, pr)
	if _, err := os.Stat(renamed(st.ReportPath(pr, 1), 2)); err != nil {
		t.Errorf("episode 2 report not renamed to __e2: %v", err)
	}
	if b, _ := os.ReadFile(renamed(st.ReportPath(pr, 1), 1)); string(b) != string(report1) {
		t.Errorf("__e1 report changed: %q", b)
	}
}

// A hand-made run with no plan copy and an adopted hash that matches neither
// the copy, HEAD nor BaseCommit: a live edit is adopted through Next as an
// unknown adopted text (AdoptedUnknown, S17.8), so the adopted hash moves to
// the live plan.
func TestNextAdoptsUnknownAdoptedText(t *testing.T) {
	e := newEnv(t)
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "plan.md")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	st, _ := e.rs()
	if err := st.Update(func(rs *state.RunState) error {
		rs.PlanHash = "adopted-nowhere"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, rs := e.rs()
	if err := os.Remove(st.PlanCopyPath(rs.PlanVersion)); err != nil {
		t.Fatal(err)
	}
	editPlan(t, e)
	e.next()
	live, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, rs = e.rs()
	if rs.PlanHash != hashText(live) || rs.PlanVersion != 2 {
		t.Errorf("plan hash %s version %d, want the live plan adopted as version 2", rs.PlanHash, rs.PlanVersion)
	}
}

// TestEngineQuestionText (R7): the unchanged-wave question says the last wave
// changed no open finding; the other escalations keep the convergence text.
func TestEngineQuestionText(t *testing.T) {
	acts := []string{graph.ActionWave, graph.ActionStop}
	if q := engineQuestion(graph.HumanFixWavesStep, acts, true); q.Question != "The last fix wave changed no open finding. What should happen next?" {
		t.Errorf("unchanged question = %q", q.Question)
	}
	if q := engineQuestion(graph.HumanFixWavesStep, acts, false); q.Question != "The final fix waves did not converge. What should happen next?" {
		t.Errorf("default question = %q", q.Question)
	}
}
