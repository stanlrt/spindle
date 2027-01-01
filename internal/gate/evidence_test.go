package gate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/testutil"
)

func initEvidenceRepo(t *testing.T) (repoDir, spindleDir string) {
	t.Helper()
	testutil.GitEnv(t)
	tmp := t.TempDir()
	repoDir = filepath.Join(tmp, "repo")
	testutil.RunGit(t, tmp, "init", "-q", "-b", "main", repoDir)
	if err := os.WriteFile(filepath.Join(repoDir, "app.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, repoDir, "add", "-A")
	testutil.RunGit(t, repoDir, "commit", "-q", "-m", "init")
	spindleDir = filepath.Join(repoDir, ".git", "spindle")
	return repoDir, spindleDir
}

func TestRecordAndLoadEvidence(t *testing.T) {
	ctx := context.Background()
	repoDir, spindleDir := initEvidenceRepo(t)

	// Write a non-empty PNG screenshot inside .spindle/ (ignored via git exclude).
	excludePath := filepath.Join(repoDir, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(excludePath, []byte(".spindle/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shotRel := filepath.Join(".spindle", "shots", "desktop.png")
	shotFull := filepath.Join(repoDir, shotRel)
	if err := os.MkdirAll(filepath.Dir(shotFull), 0o755); err != nil {
		t.Fatal(err)
	}
	shotBytes := []byte("\x89PNG\r\n\x1a\nfake-png-body")
	if err := os.WriteFile(shotFull, shotBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256(shotBytes)

	fixedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	rec, err := RecordEvidence(ctx, repoDir, spindleDir, EvidenceRequest{
		Capability:    "browser",
		URL:           "http://127.0.0.1:4173/dashboard",
		ConsoleErrors: 0,
		NetworkErrors: 0,
		Screenshots:   []string{shotRel},
		Note:          "checked desktop and narrow viewports",
		Now:           func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("RecordEvidence: %v", err)
	}
	if !rec.ValidBrowser() {
		t.Fatalf("expected ValidBrowser()=true, got problems=%v", rec.VerificationProblems())
	}
	wantCommit := testutil.RunGit(t, repoDir, "rev-parse", "HEAD")
	wantTree := testutil.RunGit(t, repoDir, "rev-parse", "HEAD^{tree}")
	if rec.Commit != wantCommit || rec.TreeSHA != wantTree {
		t.Fatalf("commit/tree = (%s, %s), want (%s, %s)", rec.Commit, rec.TreeSHA, wantCommit, wantTree)
	}
	if len(rec.Screenshots) != 1 || rec.Screenshots[0].SHA256 != hex.EncodeToString(wantSum[:]) || rec.Screenshots[0].Bytes != int64(len(shotBytes)) {
		t.Fatalf("unexpected screenshots: %+v", rec.Screenshots)
	}

	// Receipt file exists under <spindleDir>/evidence/<tree-sha>-browser.json and loads cleanly.
	loaded, ok, err := LoadEvidence(spindleDir, wantTree, "browser")
	if err != nil || !ok {
		t.Fatalf("LoadEvidence = (%+v, %v, %v)", loaded, ok, err)
	}
	if loaded.URL != rec.URL || loaded.TreeSHA != wantTree || !loaded.ValidBrowser() {
		t.Fatalf("loaded receipt mismatch: %+v", loaded)
	}

	// Missing tree SHA returns ok=false, err=nil.
	if _, ok, err := LoadEvidence(spindleDir, strings.Repeat("0", 40), "browser"); ok || err != nil {
		t.Fatalf("missing LoadEvidence = (%v, %v), want (false, nil)", ok, err)
	}

	// Tampering with tree_sha inside the JSON file is detected on load.
	receiptPath := EvidenceReceiptPath(spindleDir, wantTree, "browser")
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(raw), wantTree, strings.Repeat("a", 40), 1)
	if err := os.WriteFile(receiptPath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := LoadEvidence(spindleDir, wantTree, "browser"); ok || err == nil || !strings.Contains(err.Error(), "tampered") {
		t.Fatalf("tampered LoadEvidence = (%v, %v), want tampered error", ok, err)
	}
}

func TestRecordEvidenceRefusesDirtyAndInvalidInputs(t *testing.T) {
	ctx := context.Background()
	repoDir, spindleDir := initEvidenceRepo(t)

	// Invalid screenshot extension / empty / missing.
	txtShot := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(txtShot, []byte("text"), 0o644); err != nil {
		t.Fatal(err)
	}
	emptyShot := filepath.Join(t.TempDir(), "empty.png")
	if err := os.WriteFile(emptyShot, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	validShot := filepath.Join(t.TempDir(), "ok.png")
	if err := os.WriteFile(validShot, []byte("pngdata"), 0o644); err != nil {
		t.Fatal(err)
	}
	symShot := filepath.Join(t.TempDir(), "link.png")
	if err := os.Symlink(validShot, symShot); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		req  EvidenceRequest
		want string
	}{
		{"bad capability", EvidenceRequest{Capability: "Bad_Cap", URL: "http://localhost"}, "invalid --capability"},
		{"missing url", EvidenceRequest{Capability: "browser"}, "--url is required"},
		{"negative console", EvidenceRequest{Capability: "browser", URL: "http://localhost", ConsoleErrors: -1}, "--console-errors"},
		{"bad ext", EvidenceRequest{Capability: "browser", URL: "http://localhost", Screenshots: []string{txtShot}}, ".png, .jpg, .jpeg, or .webp"},
		{"empty shot", EvidenceRequest{Capability: "browser", URL: "http://localhost", Screenshots: []string{emptyShot}}, "is empty"},
		{"missing shot", EvidenceRequest{Capability: "browser", URL: "http://localhost", Screenshots: []string{filepath.Join(t.TempDir(), "nope.png")}}, "cannot be read"},
		{"symlink shot", EvidenceRequest{Capability: "browser", URL: "http://localhost", Screenshots: []string{symShot}}, "must not be a symlink"},
		{"control char shot", EvidenceRequest{Capability: "browser", URL: "http://localhost", Screenshots: []string{"bad\nshot.png"}}, "control characters"},
	} {
		_, err := RecordEvidence(ctx, repoDir, spindleDir, tc.req)
		var refusal *EvidenceRefusal
		if !errors.As(err, &refusal) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want EvidenceRefusal containing %q", tc.name, err, tc.want)
		}
	}

	// Dirty tracked file is refused.
	if err := os.WriteFile(filepath.Join(repoDir, "app.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := RecordEvidence(ctx, repoDir, spindleDir, EvidenceRequest{
		Capability:  "browser",
		URL:         "http://localhost:3000",
		Screenshots: []string{validShot},
	})
	if !errors.Is(err, ErrDirtyWorktree) {
		t.Fatalf("dirty tree err = %v, want ErrDirtyWorktree", err)
	}

	// Clean again, then verify console/network errors > 0 fails ValidBrowser().
	testutil.RunGit(t, repoDir, "checkout", "--", "app.txt")
	rec, err := RecordEvidence(ctx, repoDir, spindleDir, EvidenceRequest{
		Capability:    "browser",
		URL:           "http://localhost:3000",
		ConsoleErrors: 2,
		NetworkErrors: 1,
		Screenshots:   []string{validShot},
	})
	if err != nil {
		t.Fatalf("RecordEvidence with errors: %v", err)
	}
	if rec.Passed() || rec.ValidBrowser() {
		t.Fatalf("expected Passed()=false, ValidBrowser()=false for non-zero errors: %+v", rec)
	}
	if probs := strings.Join(rec.VerificationProblems(), "; "); !strings.Contains(probs, "console_errors=2") || !strings.Contains(probs, "network_errors=1") {
		t.Errorf("unexpected VerificationProblems: %q", probs)
	}

	// Corrupted screenshot entry (empty path, invalid sha256, 0 bytes) must fail ValidBrowser().
	corrupt := EvidenceReceipt{
		TreeSHA:       rec.TreeSHA,
		Commit:        rec.Commit,
		Capability:    "browser",
		URL:           "http://localhost:3000",
		ConsoleErrors: 0,
		NetworkErrors: 0,
		Screenshots: []ScreenshotEvidence{
			{Path: "", SHA256: "not-hex", Bytes: 0},
		},
	}
	if corrupt.ValidBrowser() {
		t.Fatalf("expected ValidBrowser()=false for corrupted screenshot entry")
	}
	cProbs := strings.Join(corrupt.VerificationProblems(), "; ")
	for _, want := range []string{"invalid path", "invalid sha256", "invalid byte count"} {
		if !strings.Contains(cProbs, want) {
			t.Errorf("corrupt VerificationProblems missing %q: %q", want, cProbs)
		}
	}
}
