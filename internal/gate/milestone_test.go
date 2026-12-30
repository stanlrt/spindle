package gate

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

func TestVerifyMilestonesOnTrunkAntiTautology(t *testing.T) {
	ctx := context.Background()
	seedDir := t.TempDir()
	write(t, filepath.Join(seedDir, "app.txt"), "initial\n")
	p := newProject(t, seedDir)

	checks := []trunk.File{
		{Path: "docs/spindle/tasks/feat/checks/check-new.sh", Data: []byte("#!/bin/sh\ntest -f feature.txt\n"), Exec: true},
		{Path: "docs/spindle/tasks/feat/checks/tautology.sh", Data: []byte("#!/bin/sh\ntest -f app.txt\n"), Exec: true},
	}

	// Valid task: check fails on trunk.
	goodTask := task.Task{
		ID: "feat",
		Accept: []task.Accept{
			{Rule: "feature.txt exists", Check: `"$SPINDLE_CHECKS/check-new.sh"`, Deliverable: true},
		},
	}
	probs, err := VerifyMilestonesOnTrunk(ctx, p.prover(), goodTask, checks, p.commit)
	if err != nil {
		t.Fatal(err)
	}
	if len(probs) != 0 {
		t.Errorf("good milestone check had problems: %v", probs)
	}

	// Tautology task: check already passes on trunk -> refused!
	badTask := task.Task{
		ID: "feat",
		Accept: []task.Accept{
			{Rule: "app.txt exists", Check: `"$SPINDLE_CHECKS/tautology.sh"`, Deliverable: true},
		},
	}
	probs, err = VerifyMilestonesOnTrunk(ctx, p.prover(), badTask, checks, p.commit)
	if err != nil {
		t.Fatal(err)
	}
	if len(probs) != 1 || !strings.Contains(probs[0].Rule, "already passes on trunk") {
		t.Errorf("tautology check: got %v", probs)
	}
}

func TestRunMilestonesInOrderAndCompare(t *testing.T) {
	ctx := context.Background()
	seedDir := t.TempDir()
	write(t, filepath.Join(seedDir, "app.txt"), "ok\n")
	write(t, filepath.Join(seedDir, "step1.txt"), "done\n")
	p := newProject(t, seedDir)

	trunkChecks := []trunk.File{
		{Path: "docs/spindle/tasks/t1/checks/m1.sh", Data: []byte("#!/bin/sh\ntest -f step1.txt\n"), Exec: true},
		{Path: "docs/spindle/tasks/t1/checks/m2.sh", Data: []byte("#!/bin/sh\ntest -f step2.txt\n"), Exec: true},
	}
	trunkGates := []Gate{
		{Name: "app-ok", Rule: "app is ok", Cmd: "grep -qx ok app.txt", Inputs: []string{"app.txt"}, Budget: 5 * time.Second, Blocks: Yes},
	}
	tk := task.Task{
		ID: "t1",
		Accept: []task.Accept{
			{Rule: "step 1 holds", Check: `"$SPINDLE_CHECKS/m1.sh"`},
			{Rule: "app gate holds", Gate: "app-ok"},
			{Rule: "step 2 holds", Check: `"$SPINDLE_CHECKS/m2.sh"`, Deliverable: true},
		},
	}
	res1, err := RunMilestones(ctx, Shell{}, Checkout{Dir: p.trunk.Dir(), Commit: p.commit}, tk, trunkChecks, trunkGates, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(res1) != 3 {
		t.Fatalf("got %d milestone results, want 3", len(res1))
	}
	if res1[0].Result.Outcome != Passed || res1[1].Result.Outcome != Passed || res1[2].Result.Outcome != Failed {
		t.Errorf("unexpected outcomes: %+v", res1)
	}

	// Simulate regression: step 1 broke on next run.
	res2 := []MilestoneResult{
		{Index: 0, Rule: "step 1 holds", Result: Result{Outcome: Failed, Why: "exit 1"}},
		{Index: 1, Rule: "app gate holds", Result: Result{Outcome: Passed}},
		{Index: 2, Rule: "step 2 holds", Result: Result{Outcome: Failed, Why: "exit 1"}},
	}
	diffs := CompareMilestones(res1, res2)
	if len(diffs) != 3 || diffs[0].Status != MilestoneRegressed || diffs[1].Status != MilestoneHolds || diffs[2].Status != MilestoneStillFails {
		t.Errorf("CompareMilestones = %+v", diffs)
	}
}

func TestCheckRelPathRejectsTraversal(t *testing.T) {
	for _, bad := range []string{
		"docs/spindle/tasks/a/checks/../escape.sh",
		`docs/spindle/tasks/a/checks/sub\escape.sh`,
		"docs/spindle/tasks/a/checks/",
	} {
		if _, err := checkRelPath(bad); err == nil {
			t.Errorf("checkRelPath(%q) succeeded, want error", bad)
		}
	}
	if got, err := checkRelPath("docs/spindle/tasks/a/checks/sub/run.sh"); err != nil || got != "sub/run.sh" {
		t.Errorf("checkRelPath valid = %q, %v", got, err)
	}
}
