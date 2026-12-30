package gate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/trunk"
)

func TestAddAndApproveGate(t *testing.T) {
	ctx := context.Background()

	// Create a small project with a file "app.txt" containing "ok\n".
	seedDir := t.TempDir()
	write(t, filepath.Join(seedDir, "app.txt"), "ok\n")
	p := newProject(t, seedDir)

	// Prepare a valid draft gate folder outside docs/spindle/gates/.
	draft := filepath.Join(t.TempDir(), "no-bad")
	write(t, filepath.Join(draft, "gate.toml"), `
rule   = "app.txt must say ok"
source = "test 2026-12-30"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt"]
blocks = "proposed"
`)
	write(t, filepath.Join(draft, "plants/bad.patch"), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)

	// Refuses blocks = "yes" in gate add.
	badDraft := filepath.Join(t.TempDir(), "eager")
	write(t, filepath.Join(badDraft, "gate.toml"), `
rule   = "eager"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt"]
blocks = "yes"
`)
	write(t, filepath.Join(badDraft, "plants/bad.patch"), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
	if _, err := Add(ctx, p.prover(), p.trunk, badDraft); err == nil || !strings.Contains(err.Error(), `must start as "proposed"`) {
		t.Fatalf("gate add with blocks=yes: got %v", err)
	}

	// Add valid proposed gate to trunk.
	added, err := Add(ctx, p.prover(), p.trunk, draft)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if added.Gate.Blocks != Proposed || !added.Proof.Proven() || added.Commit == "" {
		t.Fatalf("added = %+v", added)
	}

	// Approve promotes it to blocks = "yes".
	approved, err := Approve(ctx, p.prover(), p.trunk, "no-bad")
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if approved.Gate.Blocks != Yes || !approved.Proof.Proven() {
		t.Fatalf("approved = %+v", approved)
	}

	// Re-approving an already-blocking gate returns ApprovalRefusal with valid commands.
	_, err = Approve(ctx, p.prover(), p.trunk, "no-bad")
	var refusal *ApprovalRefusal
	if !errors.As(err, &refusal) || refusal.State != Yes || len(refusal.Valid) == 0 {
		t.Fatalf("re-approve: got %v", err)
	}

	// Adding an overlapping gate without compared.toml is refused.
	overlapDraft := filepath.Join(t.TempDir(), "must-not-be-empty")
	write(t, filepath.Join(overlapDraft, "gate.toml"), `
rule   = "app.txt must be non-empty"
source = "test"
owner  = "team"
cmd    = "test -s app.txt"
inputs = ["app.txt"]
`)
	write(t, filepath.Join(overlapDraft, "plants/empty.patch"), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +0,0 @@
-ok
`)
	if _, err := Add(ctx, p.prover(), p.trunk, overlapDraft); err == nil || !strings.Contains(err.Error(), `has no verdict on "no-bad"`) {
		t.Fatalf("overlap without compared.toml: got %v", err)
	}

	// Adding compared.toml makes Add and Approve succeed.
	write(t, filepath.Join(overlapDraft, "compared.toml"), `
[[compared]]
with    = "no-bad"
rule    = "app.txt must say ok"
verdict = "compatible"
reason  = "ok is non-empty"
`)
	if _, err := Add(ctx, p.prover(), p.trunk, overlapDraft); err != nil {
		t.Fatalf("Add with compared.toml: %v", err)
	}
	if _, err := Approve(ctx, p.prover(), p.trunk, "must-not-be-empty"); err != nil {
		t.Fatalf("Approve overlapping gate: %v", err)
	}
}

func TestApproveRefusesMissingVerdictForNewBlockingOverlap(t *testing.T) {
	ctx := context.Background()

	seedDir := t.TempDir()
	write(t, filepath.Join(seedDir, "app.txt"), "ok\n")
	p := newProject(t, seedDir)

	// Add proposal A first.
	draftA := filepath.Join(t.TempDir(), "prop-a")
	write(t, filepath.Join(draftA, "gate.toml"), `
rule   = "app.txt says ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt"]
`)
	write(t, filepath.Join(draftA, "plants/bad.patch"), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+nope
`)
	if _, err := Add(ctx, p.prover(), p.trunk, draftA); err != nil {
		t.Fatal(err)
	}

	// Add proposal B with verdict on A.
	draftB := filepath.Join(t.TempDir(), "prop-b")
	write(t, filepath.Join(draftB, "gate.toml"), `
rule   = "app.txt is non-empty"
source = "test"
owner  = "team"
cmd    = "test -s app.txt"
inputs = ["app.txt"]
`)
	write(t, filepath.Join(draftB, "plants/empty.patch"), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +0,0 @@
-ok
`)
	write(t, filepath.Join(draftB, "compared.toml"), `
[[compared]]
with    = "prop-a"
rule    = "app.txt says ok"
verdict = "compatible"
reason  = "ok is non-empty"
`)
	if _, err := Add(ctx, p.prover(), p.trunk, draftB); err != nil {
		t.Fatal(err)
	}

	// Approve B first; now A has no verdict on B, so approving A must be refused!
	if _, err := Approve(ctx, p.prover(), p.trunk, "prop-b"); err != nil {
		t.Fatal(err)
	}
	if _, err := Approve(ctx, p.prover(), p.trunk, "prop-a"); err == nil || !strings.Contains(err.Error(), `has no verdict on "prop-b"`) {
		t.Fatalf("Approve A without verdict on B: got %v", err)
	}

	// Withdraw B and confirm LoadFromTrunk sees Blocks == No.
	if _, err := Withdraw(ctx, p.trunk, "prop-b", "no longer needed"); err != nil {
		t.Fatal(err)
	}
	tips, err := p.trunk.Tips(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gates, _, probs, err := LoadFromTrunk(ctx, p.trunk, tips.Trunk)
	if err != nil || len(probs) > 0 {
		t.Fatalf("LoadFromTrunk: %v, %v", probs, err)
	}
	found := false
	for _, g := range gates {
		if g.Name == "prop-b" && g.Blocks == No {
			found = true
		}
	}
	if !found {
		t.Errorf("prop-b not marked blocks=no: %+v", gates)
	}
}

func TestAddRefusesGateInsideTrunkGatesDir(t *testing.T) {
	seedDir := t.TempDir()
	write(t, filepath.Join(seedDir, "app.txt"), "ok\n")
	p := newProject(t, seedDir)
	inside := filepath.Join(p.trunk.Dir(), "docs/spindle/gates/foo")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(context.Background(), p.prover(), p.trunk, inside); err == nil || !strings.Contains(err.Error(), "next git pull would fail") {
		t.Errorf("expected refusal for dir inside docs/spindle/gates/, got %v", err)
	}
}

func TestSetBlocksSingleQuotedAndMultiline(t *testing.T) {
	// Single-quoted blocks value is replaced without duplicating the key.
	in := []byte("rule = \"\"\"\nblocks = \"fake\"\n\"\"\"\nsource = 's'\nowner = 'o'\ncmd = 'true'\ninputs = ['a']\nblocks = 'proposed' # comment\n")
	got := string(setBlocks(in, Yes))
	if strings.Count(got, `blocks = "yes"`) != 1 {
		t.Fatalf("expected one blocks = \"yes\", got:\n%s", got)
	}
	if !strings.Contains(got, "blocks = \"fake\"") {
		t.Fatalf("multiline body was corrupted:\n%s", got)
	}
	if !strings.Contains(got, "# comment") {
		t.Fatalf("trailing comment lost:\n%s", got)
	}
	if _, probs := Parse(Folder{Name: "test-gate", Files: []trunk.File{
		{Path: Dir + "/test-gate/gate.toml", Data: []byte(got)},
		{Path: Dir + "/test-gate/plants/p.patch", Data: []byte("diff")},
	}}); len(probs) != 0 {
		t.Fatalf("updated gate.toml invalid: %v\n%s", probs, got)
	}
}

func TestApproveAtRefusesWhenTrunkMovedInputs(t *testing.T) {
	ctx := context.Background()
	seedDir := t.TempDir()
	write(t, filepath.Join(seedDir, "app.txt"), "ok\n")
	p := newProject(t, seedDir)
	oldBase := p.commit

	draft := filepath.Join(t.TempDir(), "app-ok")
	write(t, filepath.Join(draft, "gate.toml"), `
rule   = "app.txt must say ok"
source = "test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt"]
blocks = 'proposed'
`)
	write(t, filepath.Join(draft, "plants/bad.patch"), `diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`)
	if _, err := Add(ctx, p.prover(), p.trunk, draft); err != nil {
		t.Fatal(err)
	}
	// Move trunk touching app.txt (matching inputs).
	if _, err := p.trunk.Commit(ctx, func(s trunk.State) (trunk.Change, error) {
		return trunk.Change{Message: "touch app", Put: []trunk.File{{Path: "app.txt", Data: []byte("ok\n\n")}}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err := ApproveAt(ctx, p.prover(), p.trunk, "app-ok", oldBase)
	var refusal *ApprovalRefusal
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Why, "touched inputs") {
		t.Fatalf("expected ApprovalRefusal for moved inputs, got %v", err)
	}
}
