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
	return writeFake(t, "#!/usr/bin/env bash\necho \"fake $*\"\necho \"fake-err $*\" >&2\nexit "+rc+"\n")
}

// fakeEcho writes a spindle script that copies its stdin to stderr and exits with rc.
func fakeEcho(t *testing.T, rc string) string {
	return writeFake(t, "#!/usr/bin/env bash\ncat >&2\nexit "+rc+"\n")
}

// fakeArgsEcho writes a spindle script that prints its args and stdin to stderr and exits with rc.
func fakeArgsEcho(t *testing.T, rc string) string {
	return writeFake(t, "#!/usr/bin/env bash\necho \"args $*\" >&2\ncat >&2\nexit "+rc+"\n")
}

func writeFake(t *testing.T, script string) string {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spindle"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runHook(t *testing.T, pathDir, mode string) (int, string, string) {
	return runHookStdin(t, pathDir, mode, `{"stop_hook_active":false}`)
}

func runHookStdin(t *testing.T, pathDir, mode, stdin string) (int, string, string) {
	cmd := exec.Command("bash", "run-hook", mode)
	cmd.Env = []string{"PATH=" + pathDir + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	cmd.Stdin = strings.NewReader(stdin)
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

// R14: the idle exit of spindle check carries its own instruction, so the
// Stop hook prints it without the steps-are-ready lead line.
func TestStopIdleExitHasNoReadyLine(t *testing.T) {
	idle := "no step is ready, no agent step runs and no spindle wait is armed: start spindle wait in the background, then end the turn"
	code, _, errOut := runHook(t, writeFake(t, "#!/usr/bin/env bash\necho \""+idle+"\"\nexit 2\n"), "stop")
	if code != 2 || errOut != idle+"\n" {
		t.Fatalf("idle exit: code %d stderr %q, want only the idle line", code, errOut)
	}
	code, _, errOut = runHook(t, writeFake(t, "#!/usr/bin/env bash\necho \"run spindle next\"\nexit 2\n"), "stop")
	if code != 2 || errOut != "spindle: steps are ready. Run spindle next and act on every step before you end the turn.\nrun spindle next\n" {
		t.Fatalf("ready exit: code %d stderr %q, want the lead line and check's output", code, errOut)
	}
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

func TestCheckShell(t *testing.T) {
	payload := `{"tool_name":"Bash","tool_input":{"command":"flock /tmp/x true"}}`
	code, _, errOut := runHookStdin(t, fakeEcho(t, "2"), "check-shell", payload)
	if code != 2 || !strings.Contains(errOut, payload) {
		t.Fatalf("rc 2: code %d stderr %q", code, errOut)
	}
	for _, rc := range []string{"0", "1"} {
		if code, _, _ := runHookStdin(t, fakeEcho(t, rc), "check-shell", payload); code != 0 {
			t.Errorf("check rc %s: hook code %d, want 0", rc, code)
		}
	}
	if code, _, _ := runHookStdin(t, t.TempDir(), "check-shell", payload); code != 0 {
		t.Errorf("missing binary: code %d, want 0", code)
	}
}

func TestPreToolUse(t *testing.T) {
	payload := `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"Bash","tool_input":{"command":"spindle task approve a"}}`
	code, _, errOut := runHookStdin(t, fakeArgsEcho(t, "2"), "pre-tool-use", payload)
	if code != 2 || !strings.Contains(errOut, "args hook pre-tool-use") || !strings.Contains(errOut, payload) {
		t.Fatalf("rc 2: code %d stderr %q", code, errOut)
	}
	for _, rc := range []string{"0", "1"} {
		if code, _, _ := runHookStdin(t, fakeArgsEcho(t, rc), "pre-tool-use", payload); code != 0 {
			t.Errorf("pre-tool-use rc %s: hook code %d, want 0", rc, code)
		}
	}
	if code, _, _ := runHookStdin(t, t.TempDir(), "pre-tool-use", payload); code != 0 {
		t.Errorf("missing binary: code %d, want 0", code)
	}
}

func TestPostToolUseSteeringOnly(t *testing.T) {
	payload := `{"hook_event_name":"PostToolUse","session_id":"s1","tool_name":"Read","tool_input":{"file_path":"main.go"},"tool_response":"code"}`
	script := `#!/usr/bin/env bash
body="$(cat)"
printf '{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"args=%s payload=%s"}}\n' "$*" "$body"
exit 0
`
	code, out, errOut := runHookStdin(t, writeFake(t, script), "post-tool-use", payload)
	if code != 0 || errOut != "" {
		t.Fatalf("rc 0: code %d stderr %q", code, errOut)
	}
	if !strings.Contains(out, "args=hook post-tool-use") || !strings.Contains(out, payload) {
		t.Fatalf("stdout did not forward args/payload: %q", out)
	}
	// Steering-only: non-zero exit (1 or 2) NEVER blocks, suppresses both
	// stdout and stderr (so non-JSON bytes never leak to Claude Code), and
	// drains stdin even if the binary exited without reading it.
	for _, rc := range []string{"1", "2"} {
		noisy := "#!/usr/bin/env bash\necho 'noisy stdout'\necho 'noisy stderr' >&2\nexit " + rc + "\n"
		if code, out, errOut := runHookStdin(t, writeFake(t, noisy), "post-tool-use", payload); code != 0 || out != "" || errOut != "" {
			t.Errorf("post-tool-use noisy rc %s: code %d out %q stderr %q, want exit 0 and quiet", rc, code, out, errOut)
		}
		assertDrainsStdin(t, writeFake(t, noisy), "post-tool-use")
	}
	// Missing binary fails open (exit 0, quiet, drains stdin).
	assertDrainsStdin(t, t.TempDir(), "post-tool-use")
}

func TestUserPromptSubmitSteeringOnly(t *testing.T) {
	payload := `{"hook_event_name":"UserPromptSubmit","session_id":"s1","prompt":"hello"}`
	logFile := filepath.Join(t.TempDir(), "seen.txt")
	script := "#!/usr/bin/env bash\nprintf 'args=%s\\n%s\\n' \"$*\" \"$(cat)\" >" + logFile + "\nexit 0\n"
	code, out, errOut := runHookStdin(t, writeFake(t, script), "user-prompt-submit", payload)
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("rc 0: code %d stdout %q stderr %q", code, out, errOut)
	}
	seen, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(seen), "args=hook user-prompt-submit") || !strings.Contains(string(seen), payload) {
		t.Fatalf("spindle did not receive args/payload: %q", string(seen))
	}
	// Steering-only: even exit 1 or 2 from spindle NEVER blocks, stays quiet,
	// and drains stdin even if the binary exited without reading it.
	for _, rc := range []string{"0", "1", "2"} {
		noisy := "#!/usr/bin/env bash\necho 'noisy stdout'\necho 'noisy stderr' >&2\nexit " + rc + "\n"
		if code, out, errOut := runHookStdin(t, writeFake(t, noisy), "user-prompt-submit", payload); code != 0 || out != "" || errOut != "" {
			t.Errorf("user-prompt-submit rc %s: code %d out %q stderr %q, want exit 0 and quiet", rc, code, out, errOut)
		}
		if rc != "0" {
			assertDrainsStdin(t, writeFake(t, noisy), "user-prompt-submit")
		}
	}
	// Missing binary fails open (exit 0, quiet, drains stdin).
	assertDrainsStdin(t, t.TempDir(), "user-prompt-submit")
}

func assertDrainsStdin(t *testing.T, pathDir, mode string) {
	t.Helper()
	cmd := exec.Command("bash", "run-hook", mode)
	cmd.Env = []string{"PATH=" + pathDir + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = pr
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		t.Fatal(err)
	}
	pr.Close()
	writeErr := make(chan error, 1)
	go func() {
		_, werr := pw.Write([]byte(strings.Repeat("x", 128<<10)))
		_ = pw.Close()
		writeErr <- werr
	}()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("run-hook %s failed: %v stderr %q", mode, err, errb.String())
	}
	if werr := <-writeErr; werr != nil {
		t.Fatalf("run-hook %s did not drain stdin on exit 127: %v", mode, werr)
	}
	if out.String() != "" || errb.String() != "" {
		t.Fatalf("run-hook %s missing binary: out=%q err=%q, want quiet", mode, out.String(), errb.String())
	}
}

func TestAgentStop(t *testing.T) {
	payload := `{"hook_event_name":"SubagentStop","agent_id":"a1"}`
	code, _, errOut := runHookStdin(t, fakeArgsEcho(t, "2"), "agent-stop", payload)
	if code != 2 || !strings.Contains(errOut, "args check --agent-stop") || !strings.Contains(errOut, payload) {
		t.Fatalf("rc 2: code %d stderr %q", code, errOut)
	}
	for _, rc := range []string{"0", "1"} {
		if code, _, _ := runHookStdin(t, fakeArgsEcho(t, rc), "agent-stop", payload); code != 0 {
			t.Errorf("check rc %s: hook code %d, want 0", rc, code)
		}
	}
	if code, _, _ := runHookStdin(t, t.TempDir(), "agent-stop", payload); code != 0 {
		t.Errorf("missing binary: code %d, want 0", code)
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

func TestSessionStartTaskWorktreeSuppressesBootstrap(t *testing.T) {
	payload := `{"hook_event_name":"SessionStart","session_id":"s1","cwd":"/wt"}`
	script := `#!/usr/bin/env bash
if [ "$1" = "hook" ] && [ "$2" = "session-start" ]; then
  payload="$(cat)"
  printf 'You are the builder of task alpha.\npayload=%s\n' "$payload"
  exit 3
fi
echo "UNEXPECTED $*"
exit 0
`
	code, out, errOut := runHookStdin(t, writeFake(t, script), "session-start", payload)
	if code != 0 || errOut != "" {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	if !strings.Contains(out, "You are the builder of task alpha.") || !strings.Contains(out, "payload="+payload) {
		t.Fatalf("missing task context or stdin payload:\n%s", out)
	}
	if strings.Contains(out, "Using spindle") || strings.Contains(out, "spindle next") || strings.Contains(out, "UNEXPECTED") {
		t.Fatalf("task worktree leaked old bootstrap or called status:\n%s", out)
	}
}

func TestSessionStartOutsideWorktreePassesGreetingAndFallsBack(t *testing.T) {
	t.Run("exit 0 greeting appended with bootstrap and status", func(t *testing.T) {
		payload := `{"hook_event_name":"SessionStart","session_id":"s1"}`
		script := `#!/usr/bin/env bash
if [ "$1" = "hook" ] && [ "$2" = "session-start" ]; then
  cat >/dev/null
  echo "1 open: 1 ready (spindle serve is not running)"
  exit 0
fi
if [ "$1" = "status" ] && [ "$2" = "--brief" ]; then
  echo "run-digest"
  exit 0
fi
exit 0
`
		code, out, _ := runHookStdin(t, writeFake(t, script), "session-start", payload)
		if code != 0 {
			t.Fatalf("code %d", code)
		}
		for _, want := range []string{"# Using spindle", "1 open: 1 ready (spindle serve is not running)", "Current spindle run:\nrun-digest"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})

	t.Run("exit 1 from hook hides hook output and keeps bootstrap", func(t *testing.T) {
		script := `#!/usr/bin/env bash
if [ "$1" = "hook" ] && [ "$2" = "session-start" ]; then
  cat >/dev/null
  echo "should-not-appear"
  exit 1
fi
if [ "$1" = "status" ] && [ "$2" = "--brief" ]; then
  echo "run-digest"
  exit 0
fi
exit 0
`
		code, out, _ := runHook(t, writeFake(t, script), "session-start")
		if code != 0 || strings.Contains(out, "should-not-appear") || !strings.Contains(out, "# Using spindle") || !strings.Contains(out, "run-digest") {
			t.Fatalf("code %d out %q", code, out)
		}
	})

	t.Run("missing binary prints bootstrap, install hint, and drains stdin", func(t *testing.T) {
		// Use an explicit pipe with a payload larger than the OS pipe buffer
		// (128 KiB) so the writer completes only if run-hook drains stdin on exit 127.
		cmd := exec.Command("bash", "run-hook", "session-start")
		cmd.Env = []string{"PATH=" + t.TempDir() + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = pr
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Start(); err != nil {
			pr.Close()
			pw.Close()
			t.Fatal(err)
		}
		pr.Close()
		writeErr := make(chan error, 1)
		go func() {
			_, werr := pw.Write([]byte(strings.Repeat("x", 128<<10)))
			_ = pw.Close()
			writeErr <- werr
		}()
		if err := cmd.Wait(); err != nil {
			t.Fatalf("run-hook failed: %v stderr %q", err, errb.String())
		}
		if werr := <-writeErr; werr != nil {
			t.Fatalf("stdin was not drained on exit 127: %v", werr)
		}
		if !strings.Contains(out.String(), "# Using spindle") || !strings.Contains(out.String(), "spindle binary not found: run install.sh.") {
			t.Fatalf("out %q", out.String())
		}
	})
}

func TestStopDelegatesToTaskHook(t *testing.T) {
	payload := `{"hook_event_name":"Stop","session_id":"s1","stop_hook_active":false}`

	t.Run("task hook refuses with exit 2 and receives stdin", func(t *testing.T) {
		script := `#!/usr/bin/env bash
if [ "$1" = "check" ]; then
  exit 0
fi
if [ "$1" = "hook" ] && [ "$2" = "stop" ]; then
  body="$(cat)"
  printf 'The task alpha has no claim yet.\npayload=%s\n' "$body" >&2
  exit 2
fi
exit 0
`
		code, out, errOut := runHookStdin(t, writeFake(t, script), "stop", payload)
		if code != 2 || out != "" {
			t.Fatalf("code %d stdout %q stderr %q", code, out, errOut)
		}
		if !strings.Contains(errOut, "The task alpha has no claim yet.") || !strings.Contains(errOut, "payload="+payload) {
			t.Fatalf("stderr = %q", errOut)
		}
		if strings.Contains(errOut, "steps are ready") {
			t.Fatalf("old-engine lead line leaked into task stop refusal: %q", errOut)
		}
	})

	t.Run("task hook allows exit 0 and fails open on exit 1", func(t *testing.T) {
		for _, rc := range []string{"0", "1"} {
			script := "#!/usr/bin/env bash\nif [ \"$1\" = \"check\" ]; then exit 0; fi\ncat >/dev/null\nexit " + rc + "\n"
			if code, _, _ := runHookStdin(t, writeFake(t, script), "stop", payload); code != 0 {
				t.Errorf("hook stop rc %s: got %d, want 0", rc, code)
			}
		}
	})

	t.Run("old engine exit 2 wins before hook stop runs", func(t *testing.T) {
		script := `#!/usr/bin/env bash
if [ "$1" = "check" ]; then
  echo "run spindle next"
  exit 2
fi
echo "HOOK_STOP_CALLED" >&2
exit 2
`
		code, _, errOut := runHookStdin(t, writeFake(t, script), "stop", payload)
		if code != 2 || !strings.Contains(errOut, "steps are ready") || strings.Contains(errOut, "HOOK_STOP_CALLED") {
			t.Fatalf("code %d stderr %q", code, errOut)
		}
	})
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
	want := map[string]string{
		"SessionStart":     "session-start",
		"Stop":             "stop",
		"SubagentStop":     "agent-stop",
		"PostToolUse":      "post-tool-use",
		"UserPromptSubmit": "user-prompt-submit",
	}
	for event, mode := range want {
		groups := doc.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 ||
			groups[0].Hooks[0].Command != `"${CLAUDE_PLUGIN_ROOT}/hooks/run-hook" `+mode {
			t.Errorf("%s: %+v", event, groups)
		}
	}
	wantPre := []struct{ matcher, mode string }{
		{"AskUserQuestion", "check-ask"},
		{"Bash", "check-shell"},
		{"Agent", "check-shell"},
		{"", "pre-tool-use"},
	}
	pre := doc.Hooks["PreToolUse"]
	if len(pre) != len(wantPre) {
		t.Fatalf("PreToolUse: %d entries, want %d", len(pre), len(wantPre))
	}
	for i, w := range wantPre {
		g := pre[i]
		if g.Matcher != w.matcher || len(g.Hooks) != 1 ||
			g.Hooks[0].Command != `"${CLAUDE_PLUGIN_ROOT}/hooks/run-hook" `+w.mode {
			t.Errorf("PreToolUse[%d]: %+v, want matcher %s mode %s", i, g, w.matcher, w.mode)
		}
	}
	var plugin struct{ Name string }
	pb, _ := os.ReadFile("../.claude-plugin/plugin.json")
	if json.Unmarshal(pb, &plugin); plugin.Name != "spindle" {
		t.Errorf("plugin name %q", plugin.Name)
	}
}
