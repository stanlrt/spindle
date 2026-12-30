package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// stopPayload is the payload the test decoder reads.
type stopPayload struct {
	Step       string   `json:"step"`
	Agent      string   `json:"agent"`
	Background []string `json:"background"`
	Bad        bool     `json:"bad"`
}

// testStopDecoder decodes stopPayload; Bad makes it fail.
func testStopDecoder(payload []byte) (string, string, state.StepFacts, []string, bool) {
	var in stopPayload
	if json.Unmarshal(payload, &in) != nil || in.Bad {
		return "", "", state.StepFacts{}, nil, false
	}
	in1, out := 100, 20
	return in.Step, in.Agent, state.StepFacts{InputTokens: &in1, OutputTokens: &out}, in.Background, true
}

// testHarness is the harness name the test decoder registers under.
const testHarness = "test-harness"

func withStopDecoder(t *testing.T, d StopDecoder) {
	t.Helper()
	withStopHarness(t, testHarness, d)
}

// withStopHarness registers d as the stop decoder of harness name and
// restores the previous registration when t ends.
func withStopHarness(t *testing.T, name string, d StopDecoder) {
	t.Helper()
	oldName, old := currentStopHarness()
	RegisterStopDecoder(name, d)
	t.Cleanup(func() { RegisterStopDecoder(oldName, old) })
}

type stopResult struct {
	code   int
	stderr string
}

func agentStop(p stopPayload) stopResult {
	b, _ := json.Marshal(p)
	var errb bytes.Buffer
	code := AgentStopMain(context.Background(), bytes.NewReader(b), &errb)
	return stopResult{code, errb.String()}
}

// stopEnv starts a run with task-1/implement running and the stop decoder
// registered, and moves into the repo.
func stopEnv(t *testing.T) *env {
	t.Helper()
	withStopDecoder(t, testStopDecoder)
	e := newEnv(t)
	e.startPlan(three("")...)
	e.step(e.next(), "task-1/implement")
	t.Chdir(e.root)
	return e
}

const stopStep = "task-1/implement"

func (e *env) stopReport(body string) string {
	e.t.Helper()
	st, rs := e.rs()
	rec := rs.Steps[stopStep]
	path := rec.Report
	if path == "" {
		path = st.ReportPath(rec.ID, rec.Attempt)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return path
}

func (e *env) guardDir() string {
	st, _ := e.rs()
	return filepath.Join(st.Dir, stopGuardDir)
}

func (e *env) guardFiles(match func(string) bool) []string {
	entries, _ := os.ReadDir(e.guardDir())
	var out []string
	for _, en := range entries {
		if match(en.Name()) {
			out = append(out, en.Name())
		}
	}
	return out
}

// markingPass opens a marking pass and runs the stop-guard notes.
func (e *env) markingPass() {
	e.t.Helper()
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		e.t.Fatal(err)
	}
	defer p.close()
	p.stopGuardNotes()
}

const goodReport = "+++\nstatus = \"done\"\ntests = \"go test\"\n+++\n\nnotes\n"

func TestAgentStopAllowsReadyStepAndWritesFacts(t *testing.T) {
	e := stopEnv(t)
	e.stopReport(goodReport)
	if r := agentStop(stopPayload{Step: stopStep, Agent: "a1"}); r.code != 0 || r.stderr != "" {
		t.Fatalf("ready stop = %+v, want 0 and no output", r)
	}
	st, _ := e.rs()
	f, ok, err := st.ReadFacts(stopStep)
	if err != nil || !ok || f.AgentID != "a1" || f.InputTokens == nil || *f.InputTokens != 100 || *f.OutputTokens != 20 {
		t.Fatalf("facts = %+v ok=%v err=%v", f, ok, err)
	}
}

func TestAgentStopBlocksMissingReport(t *testing.T) {
	e := stopEnv(t)
	r := agentStop(stopPayload{Step: stopStep, Agent: "a1"})
	st, rs := e.rs()
	want := "write " + st.ReportPath(stopStep, rs.Steps[stopStep].Attempt) + " as your template says, front matter first"
	if rs.Steps[stopStep].Report != "" {
		want = "write " + rs.Steps[stopStep].Report + " as your template says, front matter first"
	}
	if r.code != 2 || !strings.Contains(r.stderr, want) {
		t.Fatalf("missing report = %+v, want 2 and %q", r, want)
	}
	if _, ok, _ := st.ReadFacts(stopStep); !ok {
		t.Error("facts not written on a blocked stop")
	}
}

func TestAgentStopBlocksBadFrontMatter(t *testing.T) {
	e := stopEnv(t)
	path := e.stopReport("status = done\n\nno front matter\n")
	r := agentStop(stopPayload{Step: stopStep})
	if r.code != 2 || !strings.Contains(r.stderr, "write "+path+" as your template says, front matter first") {
		t.Fatalf("bad front matter = %+v", r)
	}
}

func TestAgentStopBlocksLiveJob(t *testing.T) {
	e := stopEnv(t)
	e.stopReport(goodReport)
	j := e.leaky(stopStep, true)
	r := agentStop(stopPayload{Step: stopStep})
	if r.code != 2 || !strings.Contains(r.stderr, "jobs "+j.ID) ||
		!strings.Contains(r.stderr, "run spindle stop --step "+stopStep+" or spindle wait "+j.ID) {
		t.Fatalf("live job = %+v", r)
	}
}

func TestAgentStopBlocksTaggedProcess(t *testing.T) {
	e := stopEnv(t)
	e.stopReport(goodReport)
	e.leaky(stopStep, false)
	st, rs := e.rs()
	var pid int
	for _, p := range sleepers(st.JobsDir(), jobs.Selector{Run: jobs.RunToken(e.root, rs.ID), Step: stopStep}) {
		pid = p.PID
	}
	r := agentStop(stopPayload{Step: stopStep})
	if r.code != 2 || !strings.Contains(r.stderr, "processes "+strconv.Itoa(pid)) ||
		!strings.Contains(r.stderr, "run spindle stop --step "+stopStep) || strings.Contains(r.stderr, "jobs ") {
		t.Fatalf("tagged process = %+v (pid %d)", r, pid)
	}
}

func TestAgentStopBlocksBackground(t *testing.T) {
	e := stopEnv(t)
	e.stopReport(goodReport)
	r := agentStop(stopPayload{Step: stopStep, Background: []string{"bash-1", "bash-2"}})
	if r.code != 2 || !strings.Contains(r.stderr, "background work still runs: bash-1, bash-2") {
		t.Fatalf("background = %+v", r)
	}
}

func TestAgentStopThirdStopAllowedAndNoted(t *testing.T) {
	e := stopEnv(t)
	for i := 1; i <= 2; i++ {
		if r := agentStop(stopPayload{Step: stopStep}); r.code != 2 || !strings.Contains(r.stderr, "block "+strconv.Itoa(i)+" of 2") {
			t.Fatalf("stop %d = %+v, want block", i, r)
		}
	}
	if r := agentStop(stopPayload{Step: stopStep}); r.code != 0 {
		t.Fatalf("third stop = %+v, want allowed", r)
	}
	gaveUp := e.guardFiles(func(n string) bool { return strings.HasSuffix(n, gaveUpSuffix) })
	if len(gaveUp) != 1 {
		t.Fatalf("gaveup markers = %v", gaveUp)
	}
	e.markingPass()
	if !e.hasLedger(state.KindNote, "stop guard gave up on "+stopStep+" after "+strconv.Itoa(stopGuardBlocks)+" blocks") {
		t.Error("no give-up note")
	}
	if left := e.guardFiles(func(n string) bool { return strings.HasSuffix(n, gaveUpSuffix) }); len(left) != 0 {
		t.Errorf("gaveup marker not removed: %v", left)
	}
}

func TestAgentStopConcurrentStopsCountTwice(t *testing.T) {
	e := stopEnv(t)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = agentStop(stopPayload{Step: stopStep}).code
		}()
	}
	wg.Wait()
	if codes[0] != 2 || codes[1] != 2 {
		t.Fatalf("concurrent stops = %v, want both blocked", codes)
	}
	_, rs := e.rs()
	b, err := os.ReadFile(filepath.Join(e.guardDir(), state.FileName(stopStep, rs.Steps[stopStep].Attempt)))
	if err != nil || strings.TrimSpace(string(b)) != "2" {
		t.Fatalf("count = %q err=%v, want 2", b, err)
	}
	if r := agentStop(stopPayload{Step: stopStep}); r.code != 0 {
		t.Fatalf("third stop = %+v, want allowed", r)
	}
}

func TestAgentStopNoStepMarkerNoted(t *testing.T) {
	e := stopEnv(t)
	if r := agentStop(stopPayload{Bad: true}); r.code != 0 || r.stderr != "" {
		t.Fatalf("undecodable stop = %+v, want 0", r)
	}
	if r := agentStop(stopPayload{Step: ""}); r.code != 0 {
		t.Fatalf("no-step stop = %+v, want 0", r)
	}
	if got := e.guardFiles(func(n string) bool { return strings.HasPrefix(n, noStepPrefix) }); len(got) != 2 {
		t.Fatalf("no-step markers = %v, want 2", got)
	}
	e.markingPass()
	n := 0
	for _, ev := range e.ledger() {
		if ev.Kind == state.KindNote && ev.Text == "an agent stopped with no step id while agent steps ran" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("no-step notes = %d, want 2", n)
	}
	if left := e.guardFiles(func(n string) bool { return strings.HasPrefix(n, noStepPrefix) }); len(left) != 0 {
		t.Errorf("no-step markers not removed: %v", left)
	}
}

func TestAgentStopNotesOnlyWhenMarking(t *testing.T) {
	e := stopEnv(t)
	agentStop(stopPayload{Bad: true})
	p, err := openPass(context.Background(), e.root, e.opts(), false)
	if err != nil {
		t.Fatal(err)
	}
	p.stopGuardNotes()
	p.close()
	if got := e.guardFiles(func(n string) bool { return strings.HasPrefix(n, noStepPrefix) }); len(got) != 1 {
		t.Errorf("non-marking pass touched markers: %v", got)
	}
}

func TestAgentStopFailsOpen(t *testing.T) {
	t.Run("no decoder", func(t *testing.T) {
		e := stopEnv(t)
		RegisterStopDecoder(testHarness, nil)
		if r := agentStop(stopPayload{Step: stopStep}); r.code != 0 {
			t.Errorf("no decoder = %+v", r)
		}
		if got := e.guardFiles(func(string) bool { return true }); len(got) != 0 {
			t.Errorf("guard files = %v", got)
		}
	})
	t.Run("no run", func(t *testing.T) {
		withStopDecoder(t, testStopDecoder)
		e := newEnv(t)
		t.Chdir(e.root)
		if r := agentStop(stopPayload{Step: stopStep}); r.code != 0 {
			t.Errorf("no run = %+v", r)
		}
	})
	t.Run("finished run", func(t *testing.T) {
		e := stopEnv(t)
		st, _ := e.rs()
		if err := st.Update(func(cur *state.RunState) error {
			now := time.Now().UTC()
			cur.Finished = &now
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if r := agentStop(stopPayload{Step: stopStep}); r.code != 0 {
			t.Errorf("finished run = %+v", r)
		}
		if _, ok, _ := st.ReadFacts(stopStep); ok {
			t.Error("facts written for a finished run")
		}
	})
	t.Run("not a running agent step", func(t *testing.T) {
		e := stopEnv(t)
		for _, s := range []string{"plan-review", "task-9/implement", "gate/lint"} {
			if r := agentStop(stopPayload{Step: s}); r.code != 0 {
				t.Errorf("step %s = %+v", s, r)
			}
		}
		if got := e.guardFiles(func(string) bool { return true }); len(got) != 0 {
			t.Errorf("guard files = %v", got)
		}
	})
	t.Run("oversize payload", func(t *testing.T) {
		stopEnv(t)
		big := append([]byte(`{"step":"`+stopStep+`","agent":"`), bytes.Repeat([]byte("x"), maxStopPayload)...)
		big = append(big, []byte(`"}`)...)
		var errb bytes.Buffer
		if code := AgentStopMain(context.Background(), bytes.NewReader(big), &errb); code != 0 {
			t.Errorf("oversize = %d %s", code, errb.String())
		}
	})
}

// setStopRec changes the task-1/implement record.
func (e *env) setStopRec(change func(r *state.StepRecord)) {
	e.t.Helper()
	st, _ := e.rs()
	if err := st.Update(func(cur *state.RunState) error {
		change(cur.Steps[stopStep])
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestAgentStopBlocksInvalidReport(t *testing.T) {
	e := stopEnv(t)
	path := e.stopReport("+++\nstatus = \"pass\"\n\n[[finding]]\nseverity = \"minor\"\npath = \"a.go\"\nsummary = \"s\"\n+++\n")
	r := agentStop(stopPayload{Step: stopStep})
	if r.code != 2 || !strings.Contains(r.stderr, "report: ") || !strings.Contains(r.stderr, "; fix "+path+" as your template says") ||
		strings.Contains(r.stderr, "front matter first") {
		t.Fatalf("invalid report = %+v", r)
	}
}

func TestAgentStopSkipsReportForController(t *testing.T) {
	for _, role := range []model.Role{model.RoleController, ""} {
		t.Run(string(role)+"role", func(t *testing.T) {
			e := stopEnv(t)
			e.setStopRec(func(r *state.StepRecord) { r.Role = role })
			if r := agentStop(stopPayload{Step: stopStep}); r.code != 0 || strings.Contains(r.stderr, "report:") {
				t.Fatalf("role %q stop = %+v, want 0 and no report reason", role, r)
			}
		})
	}
}

func TestAgentStopCountKeyedByAttempt(t *testing.T) {
	e := stopEnv(t)
	e.setStopRec(func(r *state.StepRecord) { r.Attempt = 2 })
	if r := agentStop(stopPayload{Step: stopStep}); r.code != 2 {
		t.Fatalf("stop = %+v, want block", r)
	}
	b, err := os.ReadFile(filepath.Join(e.guardDir(), state.FileName(stopStep, 2)))
	if err != nil || strings.TrimSpace(string(b)) != "1" {
		t.Fatalf("attempt-2 count = %q err=%v, want 1", b, err)
	}
	if _, err := os.Stat(filepath.Join(e.guardDir(), state.FileName(stopStep, 1))); err == nil {
		t.Error("attempt-1 count file written")
	}
}

func TestStopGuardGaveUpEmptyMarker(t *testing.T) {
	e := stopEnv(t)
	if err := os.MkdirAll(e.guardDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	name := state.FileName(stopStep, 2) + gaveUpSuffix
	if err := os.WriteFile(filepath.Join(e.guardDir(), name), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.markingPass()
	want := "stop guard gave up on " + name + " after " + strconv.Itoa(stopGuardBlocks) + " blocks"
	found := false
	for _, ev := range e.ledger() {
		if ev.Kind == state.KindNote && ev.Text == want {
			found = true
			if ev.Step != "" || ev.Task != "" {
				t.Errorf("note step=%q task=%q, want empty", ev.Step, ev.Task)
			}
		}
	}
	if !found {
		t.Errorf("no note %q", want)
	}
	if left := e.guardFiles(func(n string) bool { return n == name }); len(left) != 0 {
		t.Errorf("marker not removed: %v", left)
	}
}

func TestStopGuardReapsLockFiles(t *testing.T) {
	e := stopEnv(t)
	dir := e.guardDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"orphan.lock", "counted", "counted.lock"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A child process holds held.lock, so TryLock is refused by the kernel
	// lock, not by the in-process gate.
	startLockHolder(t, filepath.Join(dir, "held.lock"))
	e.markingPass()
	got := e.guardFiles(func(n string) bool { return strings.HasSuffix(n, ".lock") })
	if strings.Join(got, ",") != "counted.lock,held.lock" {
		t.Fatalf("lock files after pass = %v, want counted.lock and held.lock", got)
	}
}

func TestAgentStopCancelledCtx(t *testing.T) {
	e := stopEnv(t)
	_, rs := e.rs()
	count := filepath.Join(e.guardDir(), state.FileName(stopStep, rs.Steps[stopStep].Attempt))
	if err := os.MkdirAll(e.guardDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	unlock, err := flock.Lock(count+".lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	run := func(ctx context.Context) (int, time.Duration) {
		b, _ := json.Marshal(stopPayload{Step: stopStep})
		start := time.Now()
		code := AgentStopMain(ctx, bytes.NewReader(b), &bytes.Buffer{})
		return code, time.Since(start)
	}
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if code, took := run(ctx); code != 0 || took > time.Second {
			t.Fatalf("cancelled stop = %d after %v, want 0 at once", code, took)
		}
	})
	t.Run("deadline shorter than the lock wait", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if code, took := run(ctx); code != 0 || took > stopCountLock/2 {
			t.Fatalf("deadline stop = %d after %v, want 0 well before %v", code, took, stopCountLock)
		}
	})
	if _, err := os.Stat(count); err == nil {
		t.Error("count written under a done ctx")
	}
}

func TestDecodeStop(t *testing.T) {
	withStopDecoder(t, nil)
	if _, _, _, _, ok := DecodeStop([]byte(`{"step":"x"}`)); ok {
		t.Error("ok with no decoder")
	}
	withStopDecoder(t, testStopDecoder)
	step, agent, f, bg, ok := DecodeStop([]byte(`{"step":"task-1/implement","agent":"a1","background":["b"]}`))
	if !ok || step != "task-1/implement" || agent != "a1" || f.InputTokens == nil || *f.InputTokens != 100 || len(bg) != 1 || bg[0] != "b" {
		t.Fatalf("DecodeStop = %q %q %+v %v %v", step, agent, f, bg, ok)
	}
}

func TestStopHarnessRegistered(t *testing.T) {
	withStopDecoder(t, testStopDecoder)
	if !StopHarnessRegistered(testHarness) {
		t.Errorf("%s not registered", testHarness)
	}
	for _, name := range []string{"other", ""} {
		if StopHarnessRegistered(name) {
			t.Errorf("harness %q registered", name)
		}
	}
	RegisterStopDecoder(testHarness, nil)
	if StopHarnessRegistered(testHarness) {
		t.Error("harness registered with a nil decoder")
	}
}

// stopMetric returns the metrics entry of stopStep.
func (e *env) stopMetric() metrics.Entry {
	e.t.Helper()
	entries, _, err := metrics.ReadAll(e.root)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, en := range entries {
		if en.Step == stopStep {
			return en
		}
	}
	e.t.Fatalf("no metrics entry for %s in %+v", stopStep, entries)
	return metrics.Entry{}
}

// R13: the tokens the agent-stop hook records reach the step's record and
// its metrics entry when spindle done gives no token flags.
func TestAgentStopTokensReachMetrics(t *testing.T) {
	e := stopEnv(t)
	e.stopReport(goodReport)
	if r := agentStop(stopPayload{Step: stopStep, Agent: "a1"}); r.code != 0 {
		t.Fatalf("stop = %+v", r)
	}
	e.mustDone(stopStep, "", DoneOpts{})
	_, rs := e.rs()
	if rec := rs.Steps[stopStep]; rec.InputTokens == nil || *rec.InputTokens != 100 || rec.OutputTokens == nil || *rec.OutputTokens != 20 || rec.AgentID != "a1" {
		t.Fatalf("record = %+v", rec)
	}
	en := e.stopMetric()
	if en.InputTokens == nil || *en.InputTokens != 100 || en.OutputTokens == nil || *en.OutputTokens != 20 ||
		en.TotalTokens == nil || *en.TotalTokens != 120 || en.Unmeasured {
		t.Fatalf("metrics entry = %+v", en)
	}
}

// With no facts (a harness that records no tokens), done without flags
// writes null token fields and no error.
func TestAgentStopNoFactsLeavesMetricsNull(t *testing.T) {
	e := stopEnv(t)
	e.stopReport(goodReport)
	e.mustDone(stopStep, "", DoneOpts{})
	en := e.stopMetric()
	if en.InputTokens != nil || en.OutputTokens != nil || en.TotalTokens != nil || !en.Unmeasured {
		t.Fatalf("metrics entry = %+v, want null tokens and unmeasured", en)
	}
}

// A token flag that differs from the recorded fact is refused; the same
// value is accepted.
func TestAgentStopFactsFlagMismatch(t *testing.T) {
	e := stopEnv(t)
	e.stopReport(goodReport)
	if r := agentStop(stopPayload{Step: stopStep, Agent: "a1"}); r.code != 0 {
		t.Fatalf("stop = %+v", r)
	}
	bad := 99
	err := e.done(stopStep, "", DoneOpts{InputTokens: &bad})
	if err == nil || !strings.Contains(err.Error(), "--input-tokens 99 does not match the observed 100") {
		t.Fatalf("mismatch err = %v", err)
	}
	same := 100
	e.mustDone(stopStep, "", DoneOpts{InputTokens: &same})
	if en := e.stopMetric(); en.InputTokens == nil || *en.InputTokens != 100 || en.OutputTokens == nil || *en.OutputTokens != 20 {
		t.Fatalf("metrics entry = %+v", en)
	}
}

// A malformed facts file refuses done with the file's path, and no metrics
// entry is written; nothing panics.
func TestAgentStopMalformedFacts(t *testing.T) {
	e := stopEnv(t)
	e.stopReport(goodReport)
	st, _ := e.rs()
	if err := os.MkdirAll(filepath.Dir(st.FactsPath(stopStep)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.FactsPath(stopStep), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.done(stopStep, "", DoneOpts{}); err != nil {
		t.Fatalf("malformed facts refused done: %v", err)
	}
	if !e.hasLedger("note", st.FactsPath(stopStep)) {
		t.Errorf("no ledger note names the malformed facts file %s", st.FactsPath(stopStep))
	}
	entries, _, _ := metrics.ReadAll(e.root)
	for _, en := range entries {
		if en.Step == stopStep {
			if en.TotalTokens != nil || en.InputTokens != nil || en.OutputTokens != nil {
				t.Errorf("tokens recorded from malformed facts: %+v", en)
			}
			return
		}
	}
	t.Fatalf("no metrics entry for %s after done", stopStep)
}
