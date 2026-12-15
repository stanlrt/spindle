package engine

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/testutil"
)

// finalFailLine fails a final review with an important finding that has a
// line and a minor finding that has no line.
const finalFailLine = "status = \"fail\"\n\n" +
	"[[finding]]\nseverity = \"important\"\npath = \"a.txt\"\nline = 7\nsummary = \"bad\"\n\n" +
	"[[finding]]\nseverity = \"minor\"\npath = \"b.txt\"\nsummary = \"nit\"\n"

// section returns the text of the brief section that starts with heading,
// up to the next "## " heading; "" when the brief has none.
func section(brief, heading string) string {
	_, rest, ok := strings.Cut(brief, "\n"+heading+"\n")
	if !ok {
		return ""
	}
	if i := strings.Index(rest, "\n## "); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

// TestFinalFixBriefOpenFindingsAndRun checks R5 on a final/fix-2 brief in a
// repo with no gates (the pilot run's case, gap 98): it lists every open
// finding by key with severity, file and line, and source report, under
// `## Open findings`, says minors are in scope, and still has a `## Run`
// line: the test command of the plan's leaves, since no gate applies.
func TestFinalFixBriefOpenFindingsAndRun(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	at := e.finalReviews(1, finalFailLine)
	at = e.fixWave(at, "final/fix-1", "a.txt", "fix1\n", writerDone)
	at = e.finalReviews(at, finalFailLine)
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(e.step(d, "final/fix-2").Brief)
	if err != nil {
		t.Fatal(err)
	}
	brief := string(b)
	_, rs := e.rs()
	rep := rs.Steps["final/review"].Report
	open := section(brief, "## Open findings")
	for _, want := range []string{
		"Minors are in scope.",
		"- final/review__a2#1 (important) a.txt:7: bad (report: " + rep + ")",
		"- final/review__a2#2 (minor) b.txt: nit (report: " + rep + ")",
	} {
		if !strings.Contains(open, want) {
			t.Errorf("open findings lack %q:\n%s", want, brief)
		}
	}
	if strings.Contains(open, "final/review__a1#1") {
		t.Errorf("open findings list the fixed finding of the first review:\n%s", brief)
	}
	want := "\n\n## Run\n\nspindle run --step final/fix-2 -- sh -c 'true'\n\nCopy this line; never type a step id.\n"
	if !strings.HasSuffix(brief, want) {
		t.Errorf("final fix brief with no gates does not end with the leaf test run line:\n%s", brief)
	}
}

// TestOpenFindingsSection checks the R5 section text directly: no section
// with zero open findings, and no stray ":" for a finding with no file,
// line or report.
func TestOpenFindingsSection(t *testing.T) {
	if got := openFindingsSection(nil); got != "" {
		t.Errorf("zero open findings: section %q, want none", got)
	}
	seven := 7
	for _, tc := range []struct {
		f    state.Finding
		want string
	}{
		{state.Finding{ID: "task-1/review/F-1", Severity: "minor", Path: "a.go", Line: &seven, Summary: "s", Report: "/r.md"},
			"task-1/review/F-1 (minor) a.go:7: s (report: /r.md)"},
		{state.Finding{ID: "k", Severity: "important", Path: "a.go", Summary: "s", Report: "/r.md"},
			"k (important) a.go: s (report: /r.md)"},
		{state.Finding{ID: "k", Severity: "minor", Summary: "s"}, "k (minor): s"},
	} {
		if got := findingLine(tc.f); got != tc.want {
			t.Errorf("findingLine = %q, want %q", got, tc.want)
		}
	}
}

// TestFinalReReviewDeltaInputs checks R9: the final re-review after a fix
// wave says "Scope: fix-wave delta", lists the open findings to re-check
// under `## Inputs` (no `## Open findings`), and its package base is a
// commit whose header states the delta scope and that the wave's edits are
// uncommitted.
func TestFinalReReviewDeltaInputs(t *testing.T) {
	e := loadStall(t, "sequential-final-checks")
	at := e.finalReviews(1, finalFailLine)
	at = e.fixWave(at, "final/fix-1", "a.txt", "fix1\n", writerDone)
	d, err := Next(context.Background(), e.root, stageAt(at))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(e.step(d, "final/review").Brief)
	if err != nil {
		t.Fatal(err)
	}
	brief := string(b)
	if !strings.Contains(brief, "\nScope: fix-wave delta.") {
		t.Errorf("re-review brief does not state the delta scope:\n%s", brief)
	}
	if strings.Contains(brief, "## Open findings") {
		t.Errorf("re-review brief has an Open findings section:\n%s", brief)
	}
	in := section(brief, "## Inputs")
	for _, want := range []string{"- final/review__a1#1 (important) a.txt:7: bad", "- final/review__a1#2 (minor) b.txt: nit"} {
		if !strings.Contains(in, want) {
			t.Errorf("re-review inputs lack %q:\n%s", want, brief)
		}
	}
	pkgPath := strings.TrimSpace(section(brief, "## Review package"))
	pkg, err := os.ReadFile(pkgPath)
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(pkg), "\n")
	rng, ok := strings.CutPrefix(first, "# Review package: ")
	base, _, _ := strings.Cut(rng, "..")
	if !ok || testutil.RunGit(t, e.root, "cat-file", "-t", base) != "commit" {
		t.Fatalf("package base %q is not a commit: %s", base, first)
	}
	testutil.RunGit(t, e.root, "merge-base", base, "HEAD")
	for _, want := range []string{"# Scope: fix-wave delta", "# Changes: uncommitted"} {
		if !strings.Contains(string(pkg), want) {
			t.Errorf("package lacks %q:\n%s", want, pkg)
		}
	}
}

func TestInheritInputs(t *testing.T) {
	for id, want := range map[string]bool{
		"final/review":     false,
		"final/refactor":   false,
		"task-1/implement": true,
		"final/fix-1":      true,
	} {
		if got := inheritInputs(id); got != want {
			t.Errorf("inheritInputs(%q) = %v, want %v", id, got, want)
		}
	}
}

// A final review re-run after a fix wave that consumed every minor starts
// with nil Inputs; a task step still falls back to its live record's Inputs.
func TestFinalRerunDropsFixedMinors(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	p, err := openPass(context.Background(), e.root, e.opts(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	steps := []model.Step{
		{ID: "final/review", Kind: model.StepKindAgent, Role: model.RoleFinalReviewer,
			Statuses: []model.Status{model.StatusPass}},
		{ID: "final/refactor", Kind: model.StepKindAgent, Role: model.RoleRefactorReviewer,
			Statuses: []model.Status{model.StatusPass}},
		{ID: "task-1/code-review", Kind: model.StepKindAgent, Role: model.RoleTaskReviewer, Task: "1",
			Statuses: []model.Status{model.StatusPass}},
	}
	inputs := map[string][]string{"final/review": {"r1.md"}, "final/refactor": {"r1.md"}, "task-1/code-review": {"x.md"}}
	var dec graph.Decision
	for _, s := range steps {
		p.rs.Steps[s.ID] = &state.StepRecord{ID: s.ID, Kind: s.Kind, Role: s.Role, Task: s.Task,
			State: state.StepDone, Attempt: 1, Inputs: inputs[s.ID]}
		dec.Ready = append(dec.Ready, graph.Action{Step: s})
	}
	if err := p.markRunning(&dec); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"final/review", "final/refactor"} {
		if got := p.rs.Steps[id]; got.Attempt != 2 || got.Inputs != nil {
			t.Errorf("%s re-run: attempt %d inputs %v, want attempt 2 and nil inputs", id, got.Attempt, got.Inputs)
		}
	}
	if got := p.rs.Steps["task-1/code-review"]; !slices.Equal(got.Inputs, []string{"x.md"}) {
		t.Errorf("task-1/code-review re-run inputs %v, want [x.md]", got.Inputs)
	}
}
