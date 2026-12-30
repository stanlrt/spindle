package big

import (
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
)

var update = flag.Bool("update", false, "update golden files")

func assignment() executor.Assignment {
	return executor.Assignment{
		Task: task.Task{
			ID: "export-csv", Title: "Export reports as CSV", Needs: []string{"report-model"},
			Touches: []string{"internal/report/**"}, Profile: "big",
			Accept: []task.Accept{
				{Rule: "An export read back gives the same rows", Check: "$SPINDLE_CHECKS/roundtrip.sh"},
				{Rule: `The header says "id", then \name` + "\nin this order", Question: "Which test proves the order?", Deliverable: true},
			},
		},
		TaskDir:  "docs/spindle/tasks/export-csv",
		Worktree: "/work/repo.spindle/export-csv",
		Branch:   "spindle/export-csv",
		Trunk:    "origin/main",
		Base:     "0123456789abcdef0123456789abcdef01234567",
		Attempt:  3,
		Inputs:   []executor.Input{{Task: "report-model", Interface: "report.Rows(ctx) ([]Row, error)\ntype Row struct"}},
		Messages: []string{"Use a semicolon as the separator.", "The claim was refused: the worktree is not clean."},
	}
}

func prepare(t *testing.T, e Executor, a executor.Assignment) string {
	t.Helper()
	l, err := e.Prepare(a)
	if err != nil {
		t.Fatal(err)
	}
	return l.Prompt
}

func TestPrompt(t *testing.T) {
	plain := assignment()
	plain.Attempt, plain.Inputs, plain.Messages = 1, nil, nil
	for _, tc := range []struct {
		file string
		e    Executor
		a    executor.Assignment
	}{
		{"testdata/first.golden.md", Executor{}, plain},
		{"testdata/later.golden.md", Executor{CommandLimit: 10 * time.Minute}, assignment()},
	} {
		got := prepare(t, tc.e, tc.a)
		if *update {
			if err := os.WriteFile(tc.file, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("%v (create it with -update)", err)
		}
		if got != string(want) {
			t.Errorf("the prompt differs from %s (accept it with -update):\n%s", tc.file, got)
		}
		if name := testutil.BannedNames.FindString(got); name != "" {
			t.Errorf("%s names %q, but the core knows no product", tc.file, name)
		}
	}
}

func TestPromptTellsTheExactLimit(t *testing.T) {
	const sentence = "A command in the background is stopped after "
	for limit, want := range map[time.Duration]string{
		0:                      "",
		500 * time.Millisecond: "500ms",
		time.Second:            "1 second",
		45 * time.Second:       "45 seconds",
		time.Minute:            "1 minute",
		90 * time.Second:       "90 seconds",
		30 * time.Minute:       "30 minutes",
		90 * time.Minute:       "90 minutes",
	} {
		_, after, _ := strings.Cut(prepare(t, Executor{CommandLimit: limit}, assignment()), sentence)
		if got, _, _ := strings.Cut(after, ","); got != want {
			t.Errorf("a limit of %v gives %q, want %q", limit, got, want)
		}
	}
	if l, err := (Executor{CommandLimit: -time.Second}).Prepare(assignment()); err == nil {
		t.Errorf("a negative limit gives %+v", l)
	}
}

func TestLaunchTakesTheProfile(t *testing.T) {
	l, err := Executor{Model: "m", Permission: "p"}.Prepare(assignment())
	if err != nil {
		t.Fatal(err)
	}
	if l.Name != "export-csv-3" || l.Dir != "/work/repo.spindle/export-csv" || l.Model != "m" || l.Permission != "p" {
		t.Errorf("the launch is %+v", l)
	}
}

// TestReportFormFits fills in the form of the prompt as an agent would and
// reads it with the parser that judges it.
func TestReportFormFits(t *testing.T) {
	a := assignment()
	_, rest, _ := strings.Cut(prepare(t, Executor{}, a), "```toml\n")
	form, _, ok := strings.Cut(rest, "\n```")
	if !ok {
		t.Fatal("the prompt holds no form")
	}
	var rules []string
	for _, accept := range a.Task.Accept {
		rules = append(rules, accept.Rule)
	}
	if _, problems := task.ParseReport("report.toml", []byte(form), rules); len(problems) != 3+len(rules) {
		t.Errorf("the empty form has the problems %q, want one for each empty field", problems)
	}
	filled := strings.ReplaceAll(form, `= ""`, `= "None"`)
	if _, problems := task.ParseReport("report.toml", []byte(filled), rules); len(problems) != 0 {
		t.Errorf("the filled form has the problems %q:\n%s", problems, filled)
	}
}

func TestStubIsRefused(t *testing.T) {
	a := assignment()
	a.Task.Stub = true
	if l, err := (Executor{}).Prepare(a); err == nil || !strings.Contains(err.Error(), "export-csv") {
		t.Errorf("Prepare gives %+v, %v for a stub", l, err)
	}
}

func TestFinishNeedsNothingMore(t *testing.T) {
	if err := (Executor{}).MayFinish(assignment()); err != nil {
		t.Error(err)
	}
}

func TestPreparePartInputs(t *testing.T) {
	a := assignment()
	a.Inputs = []executor.Input{
		{Task: "design/p1", Files: []string{"parts/p1/a.go", "parts/p1/b.go"}},
		{Task: "design/p2", Interface: "P2API", Files: []string{"parts/p2/c.go"}},
	}
	got := prepare(t, Executor{}, a)
	for _, want := range []string{
		"The tasks or approved parts that this one needs are on origin/main.",
		"<interface task=\"design/p1\">\nApproved files:\n- parts/p1/a.go\n- parts/p1/b.go\n</interface>",
		"<interface task=\"design/p2\">\nP2API\nApproved files:\n- parts/p2/c.go\n</interface>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("big prompt missing %q:\n%s", want, got)
		}
	}
}
