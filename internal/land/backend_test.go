package land_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

func TestDescribeIncludesFindingAnswers(t *testing.T) {
	commit := strings.Repeat("ab", 20)
	rep := task.Report{
		Summary:   "Fixes the issue.",
		Interface: "func Export()",
		NotDone:   "None",
		Evidence:  []task.Evidence{{Rule: "it works", Proof: "TestExport"}},
		Answers: []task.FindingAnswer{
			{Rule: "wrap errors", Place: "export.go:12", Resolution: task.Fixed, Reason: "wrapped with fmt.Errorf"},
			{Rule: "avoid global", Place: "export.go:30", Resolution: task.Rebutted, Reason: "immutable constant"},
		},
	}
	got := land.Describe(task.Task{ID: "a", Accept: []task.Accept{{Rule: "it works", Check: "true"}}}, commit, rep)
	if !strings.Contains(got, "## Finding answers\n\n") ||
		!strings.Contains(got, "- wrap errors (export.go:12): fixed — wrapped with fmt.Errorf\n") ||
		!strings.Contains(got, "- avoid global (export.go:30): rebutted — immutable constant\n") {
		t.Errorf("Describe missing finding answers:\n%s", got)
	}
	// ReadBack still parses BuiltFrom and Interface cleanly.
	rb := land.ReadBack("a", "Title\n\n"+got)
	if rb.BuiltFrom != commit || rb.Interface != "func Export()" {
		t.Errorf("ReadBack = %+v", rb)
	}
}

func TestDirectBackendLandAndMoved(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b")
	b := land.Direct{Trunk: s.trunk}
	if b.Lanes() != 1 {
		t.Fatalf("Lanes = %d, want 1", b.Lanes())
	}
	base, err := b.Base(ctx)
	if err != nil || base == "" {
		t.Fatalf("Base = %q, %v", base, err)
	}
	candA := s.candidate("a", "a\n")
	candB := s.candidate("b", "b\n")

	if !b.Current(land.Proof{Task: "a", Base: base, Commit: candA.Commit}, base) {
		t.Errorf("Current returned false for matching base")
	}
	if b.Current(land.Proof{Task: "a", Base: "other", Commit: candA.Commit}, base) {
		t.Errorf("Current returned true for stale base")
	}

	// Land candidate A directly onto trunk.
	if err := b.Submit(ctx, candA); err != nil {
		t.Fatalf("Submit(a): %v", err)
	}
	out, _, err := b.Lookup(ctx, candA)
	if err != nil || out != land.OutcomeLanded {
		t.Fatalf("Lookup(a) = %v, %v; want OutcomeLanded", out, err)
	}

	// Candidate B was built on old base -> Submit returns ErrMoved, Lookup returns OutcomeMoved.
	if err := b.Submit(ctx, candB); !errors.Is(err, trunk.ErrMoved) {
		t.Fatalf("Submit(b) = %v, want ErrMoved", err)
	}
	outB, _, err := b.Lookup(ctx, candB)
	if err != nil || outB != land.OutcomeMoved {
		t.Fatalf("Lookup(b) = %v, %v; want OutcomeMoved", outB, err)
	}

	// Rebuilding B on new base lets it land cleanly.
	candB2 := s.candidate("b", "b\n")
	if err := b.Submit(ctx, candB2); err != nil {
		t.Fatalf("Submit(b2): %v", err)
	}
	outB2, _, err := b.Lookup(ctx, candB2)
	if err != nil || outB2 != land.OutcomeLanded {
		t.Fatalf("Lookup(b2) = %v, %v; want OutcomeLanded", outB2, err)
	}
}
