package engine

import (
	"os"
	"strings"
	"testing"
)

func TestBriefSearchSection(t *testing.T) {
	on := searchSection(true)
	off := searchSection(false)
	if on != "## Search\n\nYou may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews." {
		t.Fatalf("on = %q", on)
	}
	if off != "## Context (controller search)\n\nDo not start subagents. The controller searched the code before dispatch; its file:line findings follow." {
		t.Fatalf("off = %q", off)
	}
}

// planReviewBrief starts a quick run and returns the text of the plan-review
// brief, the first agent step.
func (e *env) planReviewBrief(replace bool) string {
	e.t.Helper()
	if _, err := e.start(e.quickPlan(), true, replace); err != nil {
		e.t.Fatal(err)
	}
	s := e.step(e.next(), "plan-review")
	b, err := os.ReadFile(s.Brief)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

func TestBriefSearchInWrittenBrief(t *testing.T) {
	e := newEnv(t)
	brief := e.planReviewBrief(false)
	if !strings.Contains(brief, searchSection(true)) {
		t.Errorf("default brief lacks the search section:\n%s", brief)
	}
	if strings.Contains(brief, "## Context (controller search)") {
		t.Errorf("default brief has the controller-search section:\n%s", brief)
	}

	e.write(".spindle/spindle.toml", "[capabilities]\nnested_search = false\n")
	brief = e.planReviewBrief(true)
	if !strings.Contains(brief, searchSection(false)) {
		t.Errorf("nested_search = false brief lacks the controller-search section:\n%s", brief)
	}
	if strings.Contains(brief, "## Search\n") {
		t.Errorf("nested_search = false brief has the search section:\n%s", brief)
	}
}

// TestBriefSearchBeforeReviewPackage checks that implementer and reviewer
// briefs carry the search section and that the review package stays the last
// section.
func TestBriefSearchBeforeReviewPackage(t *testing.T) {
	e := newEnv(t)
	e.startPlan(three("")...)
	d := e.next()
	im := e.step(d, "task-1/implement")
	ib, err := os.ReadFile(im.Brief)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ib), searchSection(true)) {
		t.Errorf("implement brief lacks the search section:\n%s", ib)
	}
	e.write("a.txt", "1\n")
	e.agentDone(d, "task-1/implement", writerDone)
	e.next()
	e.runCmd("task-1/code-check", "true")
	rv := e.step(e.next(), "task-1/review")
	b, err := os.ReadFile(rv.Brief)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i, j := strings.Index(text, searchSection(true)), strings.Index(text, "## Review package")
	if i < 0 || j < 0 || j < i {
		t.Fatalf("review brief: search at %d, review package at %d:\n%s", i, j, text)
	}
	if strings.Contains(text[j:], "\n## ") {
		t.Errorf("a section follows the review package:\n%s", text)
	}
}
