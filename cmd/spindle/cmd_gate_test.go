package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/testutil"
)

func TestGateCommandRegisteredAndSmallCLISurface(t *testing.T) {
	if _, ok := cli.Lookup("gate"); !ok {
		t.Fatal("command gate is not registered")
	}
	// Ensure no separate check:* top-level commands were added (small-cli-surface).
	for _, forbidden := range []string{"check:edited", "check:affected", "check:full"} {
		if _, ok := cli.Lookup(forbidden); ok {
			t.Errorf("forbidden top-level command %q is registered", forbidden)
		}
	}
	var out, errb bytes.Buffer
	if code := cli.Main(context.Background(), []string{"gate"}, &out, &errb); code != 2 {
		t.Errorf("gate without subcommand: exit %d, want 2", code)
	}
	out.Reset()
	errb.Reset()
	if code := cli.Main(context.Background(), []string{"gate", "run", "--tier", "bogus"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "valid now:") {
		t.Errorf("bad tier: exit %d, stderr=%q", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := cli.Main(context.Background(), []string{"gate", "run", "--all", "--tier", "edited"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "valid now:") {
		t.Errorf("conflicting --all --tier edited: exit %d, stderr=%q", code, errb.String())
	}
	// --all --tier bogus must reject bogus tier first and never print bogus under valid now:.
	out.Reset()
	errb.Reset()
	if code := cli.Main(context.Background(), []string{"gate", "run", "--all", "--tier", "bogus"}, &out, &errb); code != 2 || strings.Contains(errb.String(), "gate run --tier bogus") {
		t.Errorf("--all --tier bogus: exit %d, stderr=%q", code, errb.String())
	}
	// Explicit empty --tier= must exit 2 instead of silently defaulting.
	out.Reset()
	errb.Reset()
	if code := cli.Main(context.Background(), []string{"gate", "run", "--tier="}, &out, &errb); code != 2 {
		t.Errorf("--tier=: exit %d, stderr=%q", code, errb.String())
	}
	// --help on subcommands writes usage to stdout and exits 0.
	for _, sub := range []string{"add", "prove", "approve", "withdraw", "evidence"} {
		out.Reset()
		errb.Reset()
		if code := cli.Main(context.Background(), []string{"gate", sub, "--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "usage: spindle gate "+sub) || errb.Len() != 0 {
			t.Errorf("gate %s --help: exit %d stdout=%q stderr=%q", sub, code, out.String(), errb.String())
		}
	}
}

func TestGateCLIWorkflowRunAddProveApprove(t *testing.T) {
	testutil.GitEnv(t)
	ctx := context.Background()
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	seed := filepath.Join(tmp, "seed")
	repo := filepath.Join(tmp, "repo")

	testutil.RunGit(t, tmp, "init", "-q", "--bare", "-b", "main", remote)
	testutil.RunGit(t, tmp, "init", "-q", "-b", "main", seed)
	if err := os.WriteFile(filepath.Join(seed, "app.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, seed, "add", "-A")
	testutil.RunGit(t, seed, "commit", "-q", "-m", "init")
	testutil.RunGit(t, seed, "push", "-q", remote, "main")
	testutil.RunGit(t, tmp, "clone", "-q", remote, repo)

	t.Chdir(repo)

	// Prepare a draft gate folder outside docs/spindle/gates/.
	draft := filepath.Join(tmp, "drafts", "app-ok")
	if err := os.MkdirAll(filepath.Join(draft, "plants"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draft, "gate.toml"), []byte(`
rule   = "app.txt must say ok"
source = "cli test"
owner  = "team"
cmd    = "grep -qx ok app.txt"
inputs = ["app.txt"]
blocks = "proposed"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draft, "plants/bad.patch"), []byte(`diff --git a/app.txt b/app.txt
--- a/app.txt
+++ b/app.txt
@@ -1 +1 @@
-ok
+bad
`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. gate add <dir>
	var out, errb bytes.Buffer
	if code := cli.Main(ctx, []string{"gate", "add", draft}, &out, &errb); code != 0 {
		t.Fatalf("gate add: exit %d, stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "added proposed gate app-ok") {
		t.Errorf("gate add stdout = %q", out.String())
	}

	// 2. gate prove <name>
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{"gate", "prove", "app-ok"}, &out, &errb); code != 0 {
		t.Fatalf("gate prove: exit %d, stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "proven gate app-ok") {
		t.Errorf("gate prove stdout = %q", out.String())
	}

	// 3. gate approve <name>
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{"gate", "approve", "app-ok"}, &out, &errb); code != 0 {
		t.Fatalf("gate approve: exit %d, stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "approved gate app-ok as blocking") {
		t.Errorf("gate approve stdout = %q", out.String())
	}

	// Re-approving returns exit 2 with valid transitions.
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{"gate", "approve", "app-ok"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "valid now:") {
		t.Errorf("re-approve: exit %d, stderr=%q", code, errb.String())
	}

	// 4. gate run --tier full (passes)
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{"gate", "run", "--tier", "full"}, &out, &errb); code != 0 {
		t.Fatalf("gate run --tier full: exit %d, stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "[PASS] app-ok") {
		t.Errorf("gate run --tier full stdout = %q", out.String())
	}

	// 5. gate run --tier affected (unconfigured fallback reports cleanly)
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{"gate", "run", "--tier", "affected"}, &out, &errb); code != 0 {
		t.Fatalf("gate run --tier affected: exit %d, stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "falling back to edited-file gate selection") {
		t.Errorf("expected affected fallback note, got %q", out.String())
	}

	// 6. Break app.txt and run `gate run --tier edited` -> fails with exit 1!
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{"gate", "run", "--tier", "edited"}, &out, &errb); code != 1 {
		t.Fatalf("gate run --tier edited on broken file: exit %d, stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "[FAILED] app-ok") {
		t.Errorf("expected [FAILED] app-ok, got %q", out.String())
	}

	// 7. gate withdraw <name> "<reason>"
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{"gate", "withdraw", "app-ok", "no longer needed"}, &out, &errb); code != 0 {
		t.Fatalf("gate withdraw: exit %d, stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "withdrew gate app-ok") {
		t.Errorf("gate withdraw stdout = %q", out.String())
	}
}

func TestGateEvidenceCLI(t *testing.T) {
	testutil.GitEnv(t)
	ctx := context.Background()
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	testutil.RunGit(t, tmp, "init", "-q", "-b", "main", repo)
	if err := os.WriteFile(filepath.Join(repo, "index.html"), []byte("<h1>ok</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, repo, "add", "-A")
	testutil.RunGit(t, repo, "commit", "-q", "-m", "init")
	t.Chdir(repo)

	shot := filepath.Join(tmp, "shot.png")
	if err := os.WriteFile(shot, []byte("\x89PNG\r\n\x1a\nbody"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing required flags exit 2.
	var out, errb bytes.Buffer
	if code := cli.Main(ctx, []string{"gate", "evidence", "--capability", "browser"}, &out, &errb); code != 2 {
		t.Fatalf("missing flags: exit %d, stderr=%q", code, errb.String())
	}

	// Valid clean recording exits 0 and writes receipt under .git/spindle/evidence/.
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{
		"gate", "evidence",
		"--capability", "browser",
		"--url", "http://127.0.0.1:4173/",
		"--console-errors", "0",
		"--network-errors", "0",
		"--screenshot", shot,
		"--note", "verified home page",
	}, &out, &errb); code != 0 {
		t.Fatalf("valid gate evidence: exit %d, stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "recorded browser evidence for tree ") {
		t.Errorf("unexpected stdout: %q", out.String())
	}
	treeSHA := testutil.RunGit(t, repo, "rev-parse", "HEAD^{tree}")
	receiptPath := filepath.Join(repo, ".git", "spindle", "evidence", treeSHA+"-browser.json")
	if _, err := os.Stat(receiptPath); err != nil {
		t.Fatalf("expected receipt at %s: %v", receiptPath, err)
	}

	// Non-zero console errors exits 1 with failure message.
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{
		"gate", "evidence",
		"--capability", "browser",
		"--url", "http://127.0.0.1:4173/",
		"--console-errors", "2",
		"--network-errors", "0",
		"--screenshot", shot,
	}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "console_errors=2") {
		t.Fatalf("nonzero console errors: exit %d stdout=%q stderr=%q", code, out.String(), errb.String())
	}

	// Missing --screenshot for browser capability exits 1 with clear verification problem.
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{
		"gate", "evidence",
		"--capability", "browser",
		"--url", "http://127.0.0.1:4173/",
		"--console-errors", "0",
		"--network-errors", "0",
	}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "no screenshots recorded") {
		t.Fatalf("missing screenshot for browser: exit %d stdout=%q stderr=%q", code, out.String(), errb.String())
	}

	// Symlinked screenshot exits 2 (refused).
	symShot := filepath.Join(tmp, "link.png")
	if err := os.Symlink(shot, symShot); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{
		"gate", "evidence",
		"--capability", "browser",
		"--url", "http://127.0.0.1:4173/",
		"--console-errors", "0",
		"--network-errors", "0",
		"--screenshot", symShot,
	}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "must not be a symlink") {
		t.Fatalf("symlinked screenshot: exit %d stdout=%q stderr=%q", code, out.String(), errb.String())
	}

	// Dirty working tree exits 2 (refused).
	if err := os.WriteFile(filepath.Join(repo, "index.html"), []byte("<h1>dirty</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	if code := cli.Main(ctx, []string{
		"gate", "evidence",
		"--capability", "browser",
		"--url", "http://127.0.0.1:4173/",
		"--console-errors", "0",
		"--network-errors", "0",
		"--screenshot", shot,
	}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "refused:") {
		t.Fatalf("dirty tree: exit %d stdout=%q stderr=%q", code, out.String(), errb.String())
	}
}
