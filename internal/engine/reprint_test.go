package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/state"
)

func (e *env) reprint(ids ...string) (string, int) {
	e.t.Helper()
	out, errOut, code := e.reprintBoth(ids...)
	if errOut != "" {
		e.t.Errorf("reprint stderr: %s", errOut)
	}
	return out, code
}

// reprintBoth returns stdout, stderr and the exit code of Reprint.
func (e *env) reprintBoth(ids ...string) (string, string, int) {
	e.t.Helper()
	var out, errb bytes.Buffer
	code := Reprint(context.Background(), e.root, ids, &out, &errb)
	return out.String(), errb.String(), code
}

func (e *env) stateBytes() []byte {
	e.t.Helper()
	st, _ := e.rs()
	b, err := os.ReadFile(st.File())
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

// promptOf returns the prompt section of a printed step.
func promptOf(t *testing.T, out string) string {
	t.Helper()
	_, rest, ok := strings.Cut(out, "--- prompt (pass verbatim) ---\n")
	body, _, ok2 := strings.Cut(rest, "--- end prompt ---")
	if !ok || !ok2 {
		t.Fatalf("no prompt in:\n%s", out)
	}
	return body
}

func TestReprintRunning(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	s := e.step(d, "task-1/implement")
	var nb bytes.Buffer
	WriteNext(&nb, d, NextFormat{})
	_, rs := e.rs()
	rec := rs.Steps["task-1/implement"]

	out, code := e.reprint("task-1/implement")
	if code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	want := "RUNNING since " + rec.Started.UTC().Format(time.RFC3339) + ": do not dispatch again unless the agent is lost\nSTEP task-1/implement\n"
	if !strings.HasPrefix(out, want) {
		t.Errorf("head: got\n%s\nwant prefix\n%s", out, want)
	}
	if got, w := promptOf(t, out), promptOf(t, nb.String()); got != w {
		t.Errorf("prompt differs from spindle next:\n%s\nvs\n%s", got, w)
	}
	for _, l := range []string{"brief: " + s.Brief + "\n", "report: " + s.Report + "\n", "model: " + s.Model + "\n", "template: implementer\n"} {
		if !strings.Contains(out, l) {
			t.Errorf("missing %q in:\n%s", l, out)
		}
	}
	if !strings.HasSuffix(out, "printed: task-1/implement\n") {
		t.Errorf("tail:\n%s", out)
	}
}

func TestReprintReadyHasNoPrompt(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	ready := e.ids(e.check())
	if len(ready) == 0 {
		t.Fatal("no ready step")
	}
	id := ready[0]
	if _, rs := e.rs(); rs.Steps[id] != nil {
		t.Fatalf("%s already has a record", id)
	}
	out, code := e.reprint(id)
	if code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	if want := id + ": ready, not dispatched: run spindle next\nprinted:\n"; out != want {
		t.Errorf("got\n%q\nwant\n%q", out, want)
	}
}

func TestReprintDoneAndArchived(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	st, rs := e.rs()
	rec := rs.Steps["plan-review"]
	if rec == nil || rec.State != state.StepDone {
		t.Fatalf("plan-review: %+v", rec)
	}
	out, code := e.reprint("plan-review")
	want := "STEP plan-review\nstate: done\nstatus: pass\nbrief: " + st.BriefPath("plan-review", rec.Attempt) +
		"\nreport: " + rec.Report + "\nprinted: plan-review\n"
	if code != 0 || out != want {
		t.Errorf("code %d, got\n%s\nwant\n%s", code, out, want)
	}

	// An archived record keyed <id>@r<n> prints the same way, with its job.
	arch := *rec
	arch.State, arch.Status, arch.JobID = state.StepStale, "", "j-1"
	if err := st.Update(func(r *state.RunState) error { r.Steps["plan-review@r1"] = &arch; return nil }); err != nil {
		t.Fatal(err)
	}
	out, code = e.reprint("plan-review@r1")
	want = "STEP plan-review@r1\nstate: stale\nbrief: " + st.BriefPath("plan-review", rec.Attempt) +
		"\nreport: " + rec.Report + "\njob: j-1\nprinted: plan-review@r1\n"
	if code != 0 || out != want {
		t.Errorf("archived: code %d, got\n%s\nwant\n%s", code, out, want)
	}
}

func TestReprintUnknown(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	out, code := e.reprint("plan-review", "nope/step")
	if code != 1 {
		t.Errorf("code %d", code)
	}
	if !strings.Contains(out, "\n\nnope/step: unknown step\nprinted: plan-review\n") {
		t.Errorf("got\n%s", out)
	}
}

func TestReprintIgnoresHeldLockAndWritesNothing(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.next()
	ready := e.ids(e.check())
	st, _ := e.rs()
	unlock, err := flock.Lock(filepath.Join(st.Dir, engineLock), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	before := e.stateBytes()
	ids := append([]string{"task-1/implement", "plan-review", "x"}, ready...)
	done := make(chan string, 1)
	go func() {
		out, _ := e.reprint(ids...)
		done <- out
	}()
	select {
	case out := <-done:
		if !strings.Contains(out, "RUNNING since") {
			t.Errorf("got\n%s", out)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Reprint blocked on the held run lock")
	}
	if after := e.stateBytes(); !bytes.Equal(before, after) {
		t.Errorf("state changed:\n%s\n---\n%s", before, after)
	}
}

func TestReprintTemplateFromGraph(t *testing.T) {
	// The emitted plan review carries the same template.
	e := newEnv(t)
	path := e.write("plan.md", planText("feat", "demo", three("")...))
	e.git("add", "plan.md")
	e.git("commit", "-q", "-m", "plan")
	if _, err := e.start(path, false, false); err != nil {
		t.Fatal(err)
	}
	s := e.step(e.next(), "plan-review")
	out, _ := e.reprint("plan-review")
	if s.Template == "" || !strings.Contains(out, "template: "+s.Template+"\n") {
		t.Errorf("graph template %q, reprint:\n%s", s.Template, out)
	}

	// A running implementer reprints the template spindle next emitted.
	e = newEnv(t)
	e.startPlan(three("")...)
	impl := e.step(e.next(), "task-1/implement")
	out, code := e.reprint("task-1/implement")
	if code != 0 || impl.Template == "" || !strings.Contains(out, "\ntemplate: "+impl.Template+"\n") {
		t.Errorf("code %d, emitted template %q, reprint:\n%s", code, impl.Template, out)
	}
}

func TestReprintErrorsToStderr(t *testing.T) {
	e := newEnv(t)
	out, errOut, code := e.reprintBoth("plan-review")
	if code != 1 {
		t.Errorf("code %d", code)
	}
	if out != "" {
		t.Errorf("stdout %q", out)
	}
	if !strings.Contains(errOut, "spindle next:") {
		t.Errorf("stderr %q", errOut)
	}
}

func TestReprintDispatchFacts(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	e.next()
	st, _ := e.rs()
	if err := st.Update(func(r *state.RunState) error {
		rec := r.Steps["task-1/implement"]
		rec.Effort, rec.Advisor, rec.Resume = "high", true, "a1"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, code := e.reprint("task-1/implement")
	if code != 0 {
		t.Fatalf("code %d:\n%s", code, out)
	}
	for _, l := range []string{"\neffort: high\n", "\nadvisor: true\n", "\nresume: a1\n"} {
		if !strings.Contains(out, l) {
			t.Errorf("missing %q in:\n%s", l, out)
		}
	}
}

func TestReprintCommandArgs(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	t.Chdir(e.root)
	var out, errb bytes.Buffer
	if code := NextCommand().Run(context.Background(), []string{"plan-review", "--json"}, &out, &errb); code != 2 {
		t.Errorf("--json with ids: code %d", code)
	}
	out.Reset()
	if code := NextCommand().Run(context.Background(), []string{"plan-review"}, &out, &errb); code != 0 || !strings.HasPrefix(out.String(), "STEP plan-review\n") {
		t.Errorf("ids: code %d\n%s", code, out.String())
	}
}

func TestReprintCheckAgentStopPassesStdin(t *testing.T) {
	stopEnv(t)
	b, _ := json.Marshal(stopPayload{Step: stopStep, Agent: "a1"})
	old := agentStopStdin
	agentStopStdin = bytes.NewReader(b)
	t.Cleanup(func() { agentStopStdin = old })
	var out, errb bytes.Buffer
	code := CheckCommand().Run(context.Background(), []string{"--agent-stop"}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), "report:") {
		t.Errorf("code %d, stderr %q", code, errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout %q", out.String())
	}
}
