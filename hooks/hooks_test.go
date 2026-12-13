package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
)

// TestMain: no hook child inherits a lock fd from the shell that ran go test.
// Every child is a direct exec.Cmd that the test waits for, so none outlives it.
func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()
	os.Exit(m.Run())
}

// fakeSpindle writes a spindle script that prints its args to stdout, a
// line to stderr, and exits with rc.
func fakeSpindle(t *testing.T, rc string) string {
	dir := t.TempDir()
	script := "#!/usr/bin/env bash\necho \"fake $*\"\necho \"fake-err $*\" >&2\nexit " + rc + "\n"
	if err := os.WriteFile(filepath.Join(dir, "spindle"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runHook(t *testing.T, pathDir, mode string) (int, string, string) {
	cmd := exec.Command("bash", "run-hook", mode)
	cmd.Env = []string{"PATH=" + pathDir + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	cmd.Stdin = strings.NewReader(`{"stop_hook_active":false}`)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errb.String()
}

func TestStopBlocksOnReadyAndFailsOpen(t *testing.T) {
	code, _, errOut := runHook(t, fakeSpindle(t, "2"), "stop")
	if code != 2 || !strings.Contains(errOut, "steps are ready") || !strings.Contains(errOut, "fake check") {
		t.Fatalf("rc 2: code %d stderr %q", code, errOut)
	}
	for _, rc := range []string{"0", "1"} {
		if code, _, _ := runHook(t, fakeSpindle(t, rc), "stop"); code != 0 {
			t.Errorf("check rc %s: hook code %d, want 0", rc, code)
		}
	}
	if code, _, _ := runHook(t, t.TempDir(), "stop"); code != 0 {
		t.Errorf("missing binary: code %d, want 0", code)
	}
}

func TestCheckAsk(t *testing.T) {
	code, _, errOut := runHook(t, fakeSpindle(t, "2"), "check-ask")
	if code != 2 || !strings.Contains(errOut, "fake-err check-ask") {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	if code, _, _ := runHook(t, t.TempDir(), "check-ask"); code != 0 {
		t.Fatalf("missing binary: code %d", code)
	}
}

func TestSessionStartPrintsBootstrap(t *testing.T) {
	code, out, _ := runHook(t, fakeSpindle(t, "0"), "session-start")
	if code != 0 || strings.HasPrefix(out, "---") || !strings.Contains(out, "spindle next") {
		t.Fatalf("code %d out %q", code, out)
	}
	if !strings.Contains(out, "Current spindle run:\nfake status --brief") {
		t.Fatalf("no status digest in %q", out)
	}
}

func TestShimSkipsItself(t *testing.T) {
	shimDir, _ := filepath.Abs("../bin")
	cmd := exec.Command(filepath.Join(shimDir, "spindle"), "version")
	cmd.Env = []string{"PATH=" + shimDir + ":" + fakeSpindle(t, "0") + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "fake version" {
		t.Fatalf("out %q err %v", out, err)
	}
}

// shimCopy writes a copy of the real shim into a new temp dir and returns the dir.
func shimCopy(t *testing.T) string {
	src, err := os.ReadFile("../bin/spindle")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spindle"), src, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Two shim copies on PATH, no real binary: must not exec each other forever.
func TestTwoShimCopiesWithoutBinaryExit127(t *testing.T) {
	c1, c2 := shimCopy(t), shimCopy(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(c1, "spindle"), "version")
	cmd.Env = []string{"PATH=" + c1 + ":" + c2 + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	var errb bytes.Buffer
	cmd.Stderr = &errb
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("shim hung with two copies on PATH (exec loop)")
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 127 {
		t.Fatalf("err %v, want exit 127; stderr %q", err, errb.String())
	}
	if !strings.Contains(errb.String(), "binary not found") {
		t.Fatalf("stderr %q", errb.String())
	}
}

// Two shim copies ahead of a fake binary: the shim must reach the fake.
func TestTwoShimCopiesFindRealBinary(t *testing.T) {
	c1, c2 := shimCopy(t), shimCopy(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(c1, "spindle"), "version")
	cmd.Env = []string{"PATH=" + c1 + ":" + c2 + ":" + fakeSpindle(t, "0") + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.Output()
	if ctx.Err() != nil {
		t.Fatalf("shim hung with two copies on PATH")
	}
	if err != nil || strings.TrimSpace(string(out)) != "fake version" {
		t.Fatalf("out %q err %v", out, err)
	}
}

func TestHooksJSON(t *testing.T) {
	b, err := os.ReadFile("hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct{ Type, Command string }
		}
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"SessionStart": "session-start", "Stop": "stop", "PreToolUse": "check-ask"}
	for event, mode := range want {
		groups := doc.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 ||
			groups[0].Hooks[0].Command != `"${CLAUDE_PLUGIN_ROOT}/hooks/run-hook" `+mode {
			t.Errorf("%s: %+v", event, groups)
		}
	}
	if doc.Hooks["PreToolUse"][0].Matcher != "AskUserQuestion" {
		t.Error("PreToolUse matcher is not AskUserQuestion")
	}
	var plugin struct{ Name string }
	pb, _ := os.ReadFile("../.claude-plugin/plugin.json")
	if json.Unmarshal(pb, &plugin); plugin.Name != "spindle" {
		t.Errorf("plugin name %q", plugin.Name)
	}
}
