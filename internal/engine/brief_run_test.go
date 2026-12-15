package engine

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// R12: every fixer brief gets a run line under its own step id.

// TestBriefRunLineParentFix checks that a parent fix brief ends with the run
// line of the command its parent check runs: the integration test plus the
// scoped gate over the parent's leaf files.
func TestBriefRunLineParentFix(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[[gates.always]]\nname = \"vet\"\ncmd = \"make vet\"\nscoped = \"vet {dirs}\"\n")
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "gate")
	e.parentCheckReady()
	e.runCmd("parent-1/check", "exit 1")
	b, err := os.ReadFile(e.step(e.next(), "parent-1/fix-1").Brief)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n\n## Run\n\nspindle run --step parent-1/fix-1 -- sh -c 'true && vet ./p'\n\nCopy this line; never type a step id.\n"
	if !strings.HasSuffix(string(b), want) {
		t.Errorf("parent fix brief does not end with the parent check run line:\n%s", b)
	}
}

// TestRunCommandsParent checks the parent fix commands directly: none for a
// parent with no integration test, else the parent check command over the
// fix's scope.
func TestRunCommandsParent(t *testing.T) {
	cfg := config.Defaults()
	cfg.Gates["always"] = []config.Gate{{Name: "vet", Cmd: "make vet", Scoped: "vet {dirs}"}}
	pl := &plan.Plan{Tasks: map[model.TaskID]*plan.Task{
		"1":   {ID: "1", Children: []model.TaskID{"1.1"}},
		"1.1": {ID: "1.1", Parent: "1", Files: []string{"src/a.go"}, Test: "go test ./src"},
	}}
	p := &pass{cfg: cfg, plan: pl}
	s := &model.Step{ID: "parent-1/fix-1", Role: model.RoleFixer, Task: "1"}
	rec := &state.StepRecord{ID: s.ID, Scope: []string{"src/a.go"}}

	got, err := p.runCommands(s, rec, "")
	if err != nil || got != nil {
		t.Errorf("no integration test: runCommands = %q, %v; want none", got, err)
	}

	pl.Tasks["1"].IntegrationTest = "make it"
	got, err = p.runCommands(s, rec, "")
	if want := []string{"make it && vet ./src"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("runCommands = %q, %v; want %q", got, err, want)
	}
}

// TestBriefRunLineFinalFix checks that a final fix brief ends with one run
// line per gate that applies to the branch, in walker.gates order: the
// always gate, then the gate of the class the branch touches; the gate of a
// class it does not touch gets no line.
func TestBriefRunLineFinalFix(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	e.write("spindle.toml", "[classes]\ntext = [\"*.txt\"]\nnever = [\"nowhere/**\"]\n\n"+
		"[[gates.always]]\nname = \"lint\"\ncmd = \"make lint\"\n\n"+
		"[[gates.text]]\nname = \"unit\"\ncmd = \"make unit\"\n\n"+
		"[[gates.never]]\nname = \"skip\"\ncmd = \"make skip\"\n")
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "gates")
	at := e.finalReviews(1, finalFail)
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(e.step(d, "final/fix-1").Brief)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n\n## Run\n\nspindle run --step final/fix-1 -- sh -c 'make lint'\n" +
		"spindle run --step final/fix-1 -- sh -c 'make unit'\n\nCopy these lines; never type a step id.\n"
	if !strings.HasSuffix(string(b), want) {
		t.Errorf("final fix brief does not end with the gate run lines:\n%s", b)
	}
}
