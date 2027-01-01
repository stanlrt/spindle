package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/preview"
)

func TestParsePreviewArgs(t *testing.T) {
	opts, help, err := parsePreviewArgs([]string{
		"--local", "--open", "--json",
		"--timeout", "5m",
		"--verify-timeout=10s",
		"docs/mocks",
	})
	if err != nil || help {
		t.Fatalf("parsePreviewArgs: err=%v help=%v", err, help)
	}
	if !opts.ForceLocal || !opts.Open || !opts.JSON ||
		opts.IdleTimeout != 5*time.Minute || opts.VerifyTimeout != 10*time.Second ||
		opts.Dir != "docs/mocks" {
		t.Fatalf("unexpected opts: %+v", opts)
	}

	// Flags after positional <dir> are also accepted, and --timeout 0 disables idle timeout.
	opts2, _, err := parsePreviewArgs([]string{"docs/mocks", "--remote", "--timeout", "0"})
	if err != nil {
		t.Fatalf("flags after dir failed: %v", err)
	}
	if !opts2.ForceRemote || !opts2.DisableIdleTimeout || opts2.Dir != "docs/mocks" {
		t.Fatalf("unexpected opts2: %+v", opts2)
	}

	// --url-cmd CLI flag is intentionally rejected (must be configured via SPINDLE_PREVIEW_URL_CMD).
	if _, _, err := parsePreviewArgs([]string{"--url-cmd", "echo https://example.com", "docs/mocks"}); err == nil {
		t.Fatal("expected --url-cmd CLI flag to be rejected")
	}

	// Conflicting --local and --remote rejected.
	if _, _, err := parsePreviewArgs([]string{"--local", "--remote", "docs/mocks"}); err == nil {
		t.Fatal("expected error for --local --remote")
	}
	// Missing <dir> rejected.
	if _, _, err := parsePreviewArgs([]string{"--local"}); err == nil {
		t.Fatal("expected error for missing <dir>")
	}
	// Help flag returns help=true.
	if _, help, err := parsePreviewArgs([]string{"--help"}); err != nil || !help {
		t.Fatalf("--help: help=%v err=%v", help, err)
	}
}

func TestPreviewCommandCLI(t *testing.T) {
	// Usage errors return exit code 2.
	var out, errb bytes.Buffer
	if code := cli.Main(context.Background(), []string{"preview", "--local", "--remote", "."}, &out, &errb); code != 2 {
		t.Fatalf("conflicting flags exit = %d, want 2 (stderr=%s)", code, errb.String())
	}

	// Help returns exit code 0.
	out.Reset()
	errb.Reset()
	if code := cli.Main(context.Background(), []string{"preview", "--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "usage: spindle preview") {
		t.Fatalf("--help exit = %d out=%q", code, out.String())
	}

	// End-to-end local JSON run exits cleanly after short idle timeout.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><html><head><title>CLI Preview</title></head><body>ok</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errb.Reset()
	code := cli.Main(context.Background(), []string{"preview", "--local", "--json", "--timeout", "100ms", dir}, &out, &errb)
	if code != 0 {
		t.Fatalf("preview CLI exit = %d, stderr=%s", code, errb.String())
	}
	var res preview.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("invalid JSON %q: %v", out.String(), err)
	}
	if res.Mode != preview.ModeLocal || len(res.Files) != 1 || res.Files[0] != "index.html" {
		t.Fatalf("unexpected CLI result: %+v", res)
	}
}
