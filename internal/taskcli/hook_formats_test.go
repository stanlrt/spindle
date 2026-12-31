package taskcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/agy"
	"github.com/stanlrt/spindle/internal/session/claude"
	"github.com/stanlrt/spindle/internal/session/codex"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
)

func runHookWithHarnesses(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	c := &call{
		ctx: context.Background(),
		options: dispatch.Options{
			Harnesses: map[string]session.Harness{
				agy.Name:   agy.New(),
				codex.Name: codex.New(),
			},
			Now:    time.Now,
			Limits: dispatch.DefaultLimits(),
		},
		args:   args,
		stdin:  strings.NewReader(stdin),
		stdout: &out,
		stderr: &errs,
	}
	return c.hook(), out.String(), errs.String()
}

func initHookTaskRepo(t *testing.T, harnessName, sessionID string) string {
	t.Helper()
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q", "-b", "main")
	testutil.RunGit(t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "init")
	spindleDir := filepath.Join(dir, workspace.Dir)
	if err := os.MkdirAll(spindleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	attemptData, err := json.Marshal(map[string]any{
		"task":    "demo-task",
		"attempt": 1,
		"harness": harnessName,
		"role":    "builder",
		"nonce":   "nonce-demo",
		"session": sessionID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spindleDir, "attempt.json"), attemptData, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestExtractHookCommandAgy(t *testing.T) {
	payload := `{"conversationId":"c1","hookEventName":"PreToolUse","toolCall":{"id":"tc1","name":"run_command","args":{"CommandLine":"spindle task approve a","WaitMsBeforeAsync":5000}}}`
	if got := extractHookCommand([]byte(payload)); got != "spindle task approve a" {
		t.Errorf("extractHookCommand(agy) = %q, want %q", got, "spindle task approve a")
	}
}

func TestHookInvalidFormatFlag(t *testing.T) {
	code, _, stderr := runHookWithHarnesses(t, "{}", "--format", "unknown", "stop")
	if code != failed || !strings.Contains(stderr, "not known") {
		t.Errorf("invalid format: exit=%d stderr=%q", code, stderr)
	}
	code, _, stderr = runHookWithHarnesses(t, "{}", "--format")
	if code != failed || !strings.Contains(stderr, "needs a value") {
		t.Errorf("missing format value: exit=%d stderr=%q", code, stderr)
	}
}

func TestHookAgyOutsideTaskAndNonGit(t *testing.T) {
	nonGit := t.TempDir()
	t.Chdir(nonGit)

	for _, tc := range []struct {
		event string
		want  string
	}{
		{"session-start", "{}"},
		{"stop", "{}"},
		{"pre-tool-use", `{"decision":"allow"}`},
	} {
		code, out, errs := runHookWithHarnesses(t, `{"conversationId":"c1","hookEventName":"SessionStart"}`, "--format", "agy", tc.event)
		if code != ok || strings.TrimSpace(out) != tc.want || errs != "" {
			t.Errorf("non-git agy %s: exit=%d out=%q err=%q, want exit=0 out=%q", tc.event, code, out, errs, tc.want)
		}
	}

	// Inside a normal git repo without .spindle/attempt.json (outside a task worktree).
	plainRepo := initNudgeRepo(t)
	t.Chdir(plainRepo)
	for _, tc := range []struct {
		event   string
		payload string
		want    string
	}{
		{"session-start", `{"conversationId":"c1","hookEventName":"SessionStart"}`, "{}"},
		{"stop", `{"conversationId":"c1","hookEventName":"Stop","fullyIdle":true}`, "{}"},
		{"pre-tool-use", `{"conversationId":"c1","hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":{"CommandLine":"echo hi","WaitMsBeforeAsync":10000}}}`, `{"decision":"allow"}`},
	} {
		// Auto-detect format (no --format flag) must also detect agy via conversationId/hookEventName.
		code, out, errs := runHookWithHarnesses(t, tc.payload, tc.event)
		if code != ok || strings.TrimSpace(out) != tc.want || errs != "" {
			t.Errorf("outside-task agy %s: exit=%d out=%q err=%q, want exit=0 out=%q", tc.event, code, out, errs, tc.want)
		}
	}
}

func TestHookAgyInTaskWorktree(t *testing.T) {
	const cid = "7402f5c5-986a-4d45-b008-3b7522de1e45"
	dir := initHookTaskRepo(t, agy.Name, cid)
	t.Chdir(dir)

	// 1. PreInvocation with invocationNum > 0 short-circuits with {} and exit 0.
	code, out, errs := runHookWithHarnesses(t,
		`{"conversationId":"`+cid+`","cwd":`+strconvQuote(dir)+`,"hookEventName":"PreInvocation","invocationNum":2}`,
		"--format=agy", "session-start",
	)
	if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
		t.Fatalf("PreInvocation num=2: exit=%d out=%q err=%q", code, out, errs)
	}

	// 2. SessionStart injects systemMessage protojson and records hook proof.
	code, out, errs = runHookWithHarnesses(t,
		`{"conversationId":"`+cid+`","cwd":`+strconvQuote(dir)+`,"hookEventName":"SessionStart"}`,
		"session-start", // auto-detected as agy
	)
	if code != ok || errs != "" {
		t.Fatalf("SessionStart: exit=%d out=%q err=%q", code, out, errs)
	}
	var inj agyInjectOutput
	if err := json.Unmarshal([]byte(out), &inj); err != nil {
		t.Fatalf("decode injectSteps %q: %v", out, err)
	}
	if len(inj.InjectSteps) != 1 || !strings.Contains(inj.InjectSteps[0].SystemMessage.SystemMessage, "demo-task") {
		t.Fatalf("unexpected injectSteps: %+v", inj)
	}

	// 3. PreInvocation with invocationNum == 0 also works (resume turn) and doesn't duplicate proof.
	code, out, errs = runHookWithHarnesses(t,
		`{"conversationId":"`+cid+`","cwd":`+strconvQuote(dir)+`,"hookEventName":"PreInvocation","invocationNum":0}`,
		"--format", "agy", "session-start",
	)
	if code != ok || errs != "" || !strings.Contains(out, `"injectSteps"`) {
		t.Fatalf("PreInvocation num=0: exit=%d out=%q err=%q", code, out, errs)
	}
	seenBytes, err := os.ReadFile(filepath.Join(dir, workspace.Dir, "seen.jsonl"))
	if err != nil {
		t.Fatalf("read seen.jsonl: %v", err)
	}
	if lines := strings.Split(strings.TrimSpace(string(seenBytes)), "\n"); len(lines) != 1 {
		t.Errorf("seen.jsonl has %d lines, want 1 (idempotent proof): %s", len(lines), seenBytes)
	}

	// 4. Stop without claim refuses with decision=continue (exit 0).
	code, out, errs = runHookWithHarnesses(t,
		`{"conversationId":"`+cid+`","cwd":`+strconvQuote(dir)+`,"hookEventName":"Stop","fullyIdle":true}`,
		"--format", "agy", "stop",
	)
	if code != ok || errs != "" {
		t.Fatalf("Stop refusal: exit=%d out=%q err=%q", code, out, errs)
	}
	var dec hookDecisionOutput
	if err := json.Unmarshal([]byte(out), &dec); err != nil {
		t.Fatalf("decode stop decision %q: %v", out, err)
	}
	if dec.Decision != "continue" || !strings.Contains(dec.Reason, "no claim yet") {
		t.Errorf("stop decision = %+v, want continue with no-claim reason", dec)
	}

	// 5. Stop with fullyIdle=false records waiting.json and returns {} (exit 0).
	code, out, errs = runHookWithHarnesses(t,
		`{"conversationId":"`+cid+`","cwd":`+strconvQuote(dir)+`,"hookEventName":"Stop","fullyIdle":false}`,
		"--format", "agy", "stop",
	)
	if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
		t.Fatalf("Stop fullyIdle=false: exit=%d out=%q err=%q", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, workspace.Dir, "waiting.json")); err != nil {
		t.Errorf("expected waiting.json after fullyIdle=false stop: %v", err)
	}

	// 6. PreToolUse: unproven session is denied (exit 0, decision=deny).
	code, out, errs = runHookWithHarnesses(t,
		`{"conversationId":"stale-id","cwd":`+strconvQuote(dir)+`,"hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":{"CommandLine":"echo hi","WaitMsBeforeAsync":5000}}}`,
		"--format", "agy", "pre-tool-use",
	)
	if code != ok || errs != "" {
		t.Fatalf("PreToolUse stale: exit=%d out=%q err=%q", code, out, errs)
	}
	dec = hookDecisionOutput{}
	if err := json.Unmarshal([]byte(out), &dec); err != nil || dec.Decision != "deny" || !strings.Contains(dec.Reason, "no hook proof") {
		t.Errorf("stale PreToolUse = %q (%+v), want deny", out, dec)
	}

	// 7. PreToolUse: 5-second WaitMsBeforeAsync overwrite for missing, null, <=0, >5000, and numeric/invalid strings.
	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"missing WaitMsBeforeAsync", `{"CommandLine":"echo hi"}`, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`},
		{"null WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":null}`, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`},
		{"zero WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":0}`, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`},
		{"negative WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":-100}`, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`},
		{"above 5000 WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":10000}`, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`},
		{"string above 5000 WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":"10000"}`, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`},
		{"string zero WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":"0"}`, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`},
		{"non-numeric string WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":"forever"}`, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`},
		{"string exact 5000 WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":"5000"}`, `{"decision":"allow"}`},
		{"exact 5000 WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":5000}`, `{"decision":"allow"}`},
		{"below 5000 WaitMsBeforeAsync", `{"CommandLine":"echo hi","WaitMsBeforeAsync":2000}`, `{"decision":"allow"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{"conversationId":"` + cid + `","cwd":` + strconvQuote(dir) + `,"hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":` + tc.args + `}}`
			code, out, errs := runHookWithHarnesses(t, payload, "--format", "agy", "pre-tool-use")
			if code != ok || strings.TrimSpace(out) != tc.want || errs != "" {
				t.Errorf("exit=%d out=%q err=%q, want exit=0 out=%q", code, out, errs, tc.want)
			}
		})
	}

	// 8. PreToolUse: privileged spindle command is denied even for a proven builder session.
	code, out, errs = runHookWithHarnesses(t,
		`{"conversationId":"`+cid+`","cwd":`+strconvQuote(dir)+`,"hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":{"CommandLine":"spindle task approve demo-task","WaitMsBeforeAsync":5000}}}`,
		"--format", "agy", "pre-tool-use",
	)
	if code != ok || errs != "" {
		t.Fatalf("PreToolUse privileged: exit=%d out=%q err=%q", code, out, errs)
	}
	dec = hookDecisionOutput{}
	if err := json.Unmarshal([]byte(out), &dec); err != nil || dec.Decision != "deny" || !strings.Contains(dec.Reason, "cannot run") {
		t.Errorf("privileged agy PreToolUse = %q (%+v), want deny with cannot run", out, dec)
	}

	// 9. PreToolUse: non-run_command tool is allowed without overwrite.
	code, out, errs = runHookWithHarnesses(t,
		`{"conversationId":"`+cid+`","cwd":`+strconvQuote(dir)+`,"hookEventName":"PreToolUse","toolCall":{"name":"read_file","args":{"Path":"README.md"}}}`,
		"--format", "agy", "pre-tool-use",
	)
	if code != ok || strings.TrimSpace(out) != `{"decision":"allow"}` || errs != "" {
		t.Errorf("non-run_command PreToolUse: exit=%d out=%q err=%q", code, out, errs)
	}
}

func TestHookCodexFormat(t *testing.T) {
	// Outside git repo -> silent exit 0.
	t.Chdir(t.TempDir())
	for _, ev := range []string{"session-start", "stop", "pre-tool-use"} {
		code, out, errs := runHookWithHarnesses(t, `{"session_id":"s1","hook_event_name":"SessionStart"}`, "--format", "codex", ev)
		if code != ok || out != "" || errs != "" {
			t.Errorf("non-git codex %s: exit=%d out=%q err=%q", ev, code, out, errs)
		}
	}

	// Outside task worktree -> silent exit 0.
	plainRepo := initNudgeRepo(t)
	t.Chdir(plainRepo)
	for _, ev := range []string{"session-start", "stop", "pre-tool-use"} {
		code, out, errs := runHookWithHarnesses(t, `{"session_id":"s1","hook_event_name":"SessionStart"}`, "--format", "codex", ev)
		if code != ok || out != "" || errs != "" {
			t.Errorf("outside-task codex %s: exit=%d out=%q err=%q", ev, code, out, errs)
		}
	}

	// Inside task worktree.
	const sid = "01a2bc91-e250-7512-9e9c-dc1a1c9deab7"
	dir := initHookTaskRepo(t, codex.Name, sid)
	t.Chdir(dir)

	// SessionStart emits plain text context and exits 0.
	code, out, errs := runHookWithHarnesses(t,
		`{"session_id":"`+sid+`","cwd":`+strconvQuote(dir)+`,"hook_event_name":"SessionStart","source":"startup"}`,
		"--format", "codex", "session-start",
	)
	if code != ok || errs != "" || !strings.Contains(out, "demo-task") {
		t.Fatalf("codex session-start: exit=%d out=%q err=%q", code, out, errs)
	}

	// Stop without claim emits {"decision":"block","reason":...} and exits 0.
	code, out, errs = runHookWithHarnesses(t,
		`{"session_id":"`+sid+`","cwd":`+strconvQuote(dir)+`,"hook_event_name":"Stop"}`,
		"--format", "codex", "stop",
	)
	if code != ok || errs != "" {
		t.Fatalf("codex stop: exit=%d out=%q err=%q", code, out, errs)
	}
	var dec hookDecisionOutput
	if err := json.Unmarshal([]byte(out), &dec); err != nil || dec.Decision != "block" || !strings.Contains(dec.Reason, "no claim yet") {
		t.Errorf("codex stop decision = %q (%+v), want block", out, dec)
	}

	// PreToolUse with unproven session emits {"decision":"block","reason":...} and exits 0.
	code, out, errs = runHookWithHarnesses(t,
		`{"session_id":"other-sid","cwd":`+strconvQuote(dir)+`,"hook_event_name":"PreToolUse","tool_input":{"command":"echo hi"}}`,
		"--format", "codex", "pre-tool-use",
	)
	if code != ok || errs != "" {
		t.Fatalf("codex pre-tool-use: exit=%d out=%q err=%q", code, out, errs)
	}
	dec = hookDecisionOutput{}
	if err := json.Unmarshal([]byte(out), &dec); err != nil || dec.Decision != "block" || !strings.Contains(dec.Reason, "no hook proof") {
		t.Errorf("codex pre-tool-use decision = %q (%+v), want block", out, dec)
	}

	// PreToolUse with proven session running privileged spindle command emits {"decision":"block","reason":...} and exits 0.
	code, out, errs = runHookWithHarnesses(t,
		`{"session_id":"`+sid+`","cwd":`+strconvQuote(dir)+`,"hook_event_name":"PreToolUse","tool_input":{"command":"spindle task approve demo-task"}}`,
		"--format", "codex", "pre-tool-use",
	)
	if code != ok || errs != "" {
		t.Fatalf("codex pre-tool-use privileged: exit=%d out=%q err=%q", code, out, errs)
	}
	dec = hookDecisionOutput{}
	if err := json.Unmarshal([]byte(out), &dec); err != nil || dec.Decision != "block" || !strings.Contains(dec.Reason, "cannot run") {
		t.Errorf("privileged codex pre-tool-use = %q (%+v), want block with cannot run", out, dec)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// initSpindleRepo creates a git repository with a bare remote, .spindle.toml,
// and optionally an open task committed on main so Board() reports a non-empty greeting.
func initSpindleRepo(t *testing.T, withOpenTask bool) string {
	t.Helper()
	top := t.TempDir()
	remote := filepath.Join(top, "remote.git")
	seed := filepath.Join(top, "seed")
	repo := filepath.Join(top, "repo")
	testutil.RunGit(t, top, "init", "-q", "--bare", "-b", "main", remote)
	testutil.RunGit(t, top, "init", "-q", "-b", "main", seed)
	writeTestFile(t, filepath.Join(seed, ".spindle.toml"), "[profiles.big]\nharness = \"claude\"\n")
	if withOpenTask {
		writeTestFile(t, filepath.Join(seed, "docs/spindle/tasks/demo/task.toml"), "title = \"Demo task\"\n")
		writeTestFile(t, filepath.Join(seed, "docs/spindle/tasks/demo/spec.md"), "# Demo\n")
	}
	testutil.RunGit(t, seed, "add", "-A")
	testutil.RunGit(t, seed, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")
	testutil.RunGit(t, seed, "push", "-q", remote, "main")
	testutil.RunGit(t, top, "clone", "-q", remote, repo)
	return repo
}

func TestHookSessionStartZeroInstallAllFormats(t *testing.T) {
	t.Run("claude .spindle.toml only without CLAUDE_PLUGIN_ROOT injects using-spindle", func(t *testing.T) {
		t.Setenv("CLAUDE_PLUGIN_ROOT", "")
		repo := initSpindleRepo(t, false)
		t.Chdir(repo)
		code, out, errs := runHookWithHarnesses(t, `{"hook_event_name":"SessionStart","session_id":"s1"}`, "session-start")
		if code != ok || errs != "" {
			t.Fatalf("exit=%d out=%q err=%q", code, out, errs)
		}
		if !strings.HasPrefix(out, "# Using spindle") || strings.Contains(out, "name: using-spindle") {
			t.Errorf("unexpected output:\n%s", out)
		}
	})

	t.Run("claude .spindle.toml only with CLAUDE_PLUGIN_ROOT stays silent to avoid duplication", func(t *testing.T) {
		t.Setenv("CLAUDE_PLUGIN_ROOT", "/opt/spindle-plugin")
		repo := initSpindleRepo(t, false)
		t.Chdir(repo)
		code, out, errs := runHookWithHarnesses(t, `{"hook_event_name":"SessionStart","session_id":"s1"}`, "session-start")
		if code != ok || out != "" || errs != "" {
			t.Fatalf("exit=%d out=%q err=%q, want quiet exit 0", code, out, errs)
		}
	})

	t.Run("claude with open task prepends using-spindle only when CLAUDE_PLUGIN_ROOT is empty", func(t *testing.T) {
		repo := initSpindleRepo(t, true)
		t.Chdir(repo)

		t.Setenv("CLAUDE_PLUGIN_ROOT", "")
		code, out, errs := runHookWithHarnesses(t, `{"hook_event_name":"SessionStart","session_id":"s1"}`, "session-start")
		if code != ok || errs != "" {
			t.Fatalf("no plugin root: exit=%d err=%q", code, errs)
		}
		if !strings.HasPrefix(out, "# Using spindle") || !strings.Contains(out, "\n\n1 open:") || !strings.Contains(out, "demo") {
			t.Errorf("no plugin root: want skill + blank line + greeting, got:\n%s", out)
		}

		t.Setenv("CLAUDE_PLUGIN_ROOT", "/opt/spindle-plugin")
		code, out, errs = runHookWithHarnesses(t, `{"hook_event_name":"SessionStart","session_id":"s1"}`, "session-start")
		if code != ok || errs != "" {
			t.Fatalf("with plugin root: exit=%d err=%q", code, errs)
		}
		if strings.Contains(out, "# Using spindle") || !strings.Contains(out, "demo") {
			t.Errorf("with plugin root: want greeting only, got:\n%s", out)
		}
	})

	t.Run("claude plain git repo without .spindle.toml or tasks stays silent", func(t *testing.T) {
		t.Setenv("CLAUDE_PLUGIN_ROOT", "")
		plain := initNudgeRepo(t)
		t.Chdir(plain)
		code, out, errs := runHookWithHarnesses(t, `{"hook_event_name":"SessionStart","session_id":"s1"}`, "session-start")
		if code != ok || out != "" || errs != "" {
			t.Fatalf("plain repo: exit=%d out=%q err=%q", code, out, errs)
		}
	})

	t.Run("agy injects using-spindle and greeting on SessionStart, resets on PreInvocation, and skips subagents", func(t *testing.T) {
		repo := initSpindleRepo(t, false)
		t.Chdir(repo)

		// SessionStart emits injectSteps with using-spindle for root conversation.
		code, out, errs := runHookWithHarnesses(t, `{"conversationId":"c1","rootConversationId":"c1","hookEventName":"SessionStart"}`, "--format", "agy", "session-start")
		if code != ok || errs != "" {
			t.Fatalf("agy SessionStart: exit=%d out=%q err=%q", code, out, errs)
		}
		var inj agyInjectOutput
		if err := json.Unmarshal([]byte(out), &inj); err != nil {
			t.Fatalf("decode injectSteps %q: %v", out, err)
		}
		if len(inj.InjectSteps) != 1 || !strings.HasPrefix(inj.InjectSteps[0].SystemMessage.SystemMessage, "# Using spindle") {
			t.Fatalf("unexpected agy injectSteps: %+v", inj)
		}

		// Subagent SessionStart (rootConversationId != conversationId) returns {}.
		code, out, errs = runHookWithHarnesses(t, `{"conversationId":"sub-1","rootConversationId":"c1","hookEventName":"SessionStart"}`, "--format", "agy", "session-start")
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy subagent SessionStart: exit=%d out=%q err=%q, want {}", code, out, errs)
		}

		// Outside a task worktree, PreInvocation invocationNum == 0 returns {}
		// (resets nudge counter, never re-injects using-spindle).
		code, out, errs = runHookWithHarnesses(t, `{"conversationId":"c1","rootConversationId":"c1","hookEventName":"PreInvocation","invocationNum":0}`, "--format", "agy", "session-start")
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy outside-task PreInvocation num=0: exit=%d out=%q err=%q, want {}", code, out, errs)
		}

		// PreInvocation invocationNum > 0 returns {}.
		code, out, errs = runHookWithHarnesses(t, `{"conversationId":"c1","rootConversationId":"c1","hookEventName":"PreInvocation","invocationNum":1}`, "--format", "agy", "session-start")
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy PreInvocation num=1: exit=%d out=%q err=%q", code, out, errs)
		}

		// With an open task, agy injects both using-spindle and the board greeting on SessionStart.
		busyRepo := initSpindleRepo(t, true)
		t.Chdir(busyRepo)
		code, out, errs = runHookWithHarnesses(t, `{"conversationId":"c2","hookEventName":"SessionStart"}`, "session-start")
		if code != ok || errs != "" {
			t.Fatalf("agy busy SessionStart: exit=%d out=%q err=%q", code, out, errs)
		}
		inj = agyInjectOutput{}
		if err := json.Unmarshal([]byte(out), &inj); err != nil {
			t.Fatalf("decode busy injectSteps %q: %v", out, err)
		}
		if len(inj.InjectSteps) != 1 {
			t.Fatalf("unexpected busy injectSteps: %+v", inj)
		}
		msg := inj.InjectSteps[0].SystemMessage.SystemMessage
		if !strings.HasPrefix(msg, "# Using spindle") || !strings.Contains(msg, "demo") {
			t.Errorf("agy busy systemMessage missing skill or greeting:\n%s", msg)
		}
	})

	t.Run("codex emits using-spindle and greeting in spindle repo", func(t *testing.T) {
		repo := initSpindleRepo(t, false)
		t.Chdir(repo)
		code, out, errs := runHookWithHarnesses(t, `{"session_id":"s1","hook_event_name":"SessionStart"}`, "--format", "codex", "session-start")
		if code != ok || errs != "" {
			t.Fatalf("codex control-only: exit=%d err=%q", code, errs)
		}
		if !strings.HasPrefix(out, "# Using spindle") || strings.Contains(out, "name: using-spindle") {
			t.Errorf("codex control-only unexpected out:\n%s", out)
		}

		busyRepo := initSpindleRepo(t, true)
		t.Chdir(busyRepo)
		code, out, errs = runHookWithHarnesses(t, `{"session_id":"s1","hook_event_name":"SessionStart"}`, "--format", "codex", "session-start")
		if code != ok || errs != "" {
			t.Fatalf("codex busy: exit=%d err=%q", code, errs)
		}
		if !strings.HasPrefix(out, "# Using spindle") || !strings.Contains(out, "\n\n1 open:") || !strings.Contains(out, "demo") {
			t.Errorf("codex busy unexpected out:\n%s", out)
		}
	})

	t.Run("stdin cwd opens target repo from unrelated OS working directory across all formats", func(t *testing.T) {
		t.Setenv("CLAUDE_PLUGIN_ROOT", "")
		repo := initSpindleRepo(t, true)
		unrelatedDir := t.TempDir()
		t.Chdir(unrelatedDir)

		// Agy: OS cwd is unrelated, stdin cwd points to repo.
		code, out, errs := runHookWithHarnesses(t,
			`{"conversationId":"c-cwd","cwd":`+strconvQuote(repo)+`,"hookEventName":"SessionStart"}`,
			"--format", "agy", "session-start",
		)
		if code != ok || errs != "" {
			t.Fatalf("agy cwd: exit=%d out=%q err=%q", code, out, errs)
		}
		var inj agyInjectOutput
		if err := json.Unmarshal([]byte(out), &inj); err != nil || len(inj.InjectSteps) != 1 || !strings.Contains(inj.InjectSteps[0].SystemMessage.SystemMessage, "demo") {
			t.Fatalf("agy cwd did not open target repo: %q", out)
		}

		// Claude: OS cwd is unrelated, stdin cwd points to repo.
		code, out, errs = runHookWithHarnesses(t,
			`{"session_id":"s-cwd","cwd":`+strconvQuote(repo)+`,"hook_event_name":"SessionStart"}`,
			"session-start",
		)
		if code != ok || errs != "" || !strings.HasPrefix(out, "# Using spindle") || !strings.Contains(out, "demo") {
			t.Fatalf("claude cwd: exit=%d out=%q err=%q", code, out, errs)
		}

		// Codex: OS cwd is unrelated, stdin cwd points to repo.
		code, out, errs = runHookWithHarnesses(t,
			`{"session_id":"s-cwd","cwd":`+strconvQuote(repo)+`,"hook_event_name":"SessionStart"}`,
			"--format", "codex", "session-start",
		)
		if code != ok || errs != "" || !strings.HasPrefix(out, "# Using spindle") || !strings.Contains(out, "demo") {
			t.Fatalf("codex cwd: exit=%d out=%q err=%q", code, out, errs)
		}
	})
}

func TestHookAgyAndCodexNudgeAdvisory(t *testing.T) {
	t.Setenv(nudgeTokensEnv, "")
	t.Setenv("SPINDLE_ROLE", "")
	repo := initNudgeRepo(t)
	writeTestFile(t, filepath.Join(repo, ".spindle.toml"), "[profiles.big]\nnudge_tokens = 100\n")
	bigBody := strings.Repeat("a", 500)

	t.Run("agy post-tool-use emits overwriteResult, respects subagents, and resets on PreInvocation num=0", func(t *testing.T) {
		// Reading docs/spindle/** does not trigger nudge -> {}.
		code, out, errs := runHookWithHarnesses(t,
			`{"conversationId":"agy-orch-1","rootConversationId":"agy-orch-1","cwd":`+strconvQuote(repo)+`,"hookEventName":"PostToolUse","toolCall":{"name":"read_file","args":{"Path":`+strconvQuote(filepath.Join(repo, ".spindle.toml"))+`}},"result":`+strconvQuote(bigBody)+`}`,
			"post-tool-use",
		)
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy docs read: exit=%d out=%q err=%q", code, out, errs)
		}

		// Subagent PostToolUse (conversationId != rootConversationId) is skipped -> {}.
		code, out, errs = runHookWithHarnesses(t,
			`{"conversationId":"agy-sub-1","rootConversationId":"agy-orch-1","cwd":`+strconvQuote(repo)+`,"hookEventName":"PostToolUse","toolCall":{"name":"read_file","args":{"Path":`+strconvQuote(filepath.Join(repo, "internal/app/main.go"))+`}},"result":`+strconvQuote(bigBody)+`}`,
			"post-tool-use",
		)
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy subagent read: exit=%d out=%q err=%q, want {}", code, out, errs)
		}

		// Reading product code exceeding threshold with explicit "result" string emits overwriteResult.
		code, out, errs = runHookWithHarnesses(t,
			`{"conversationId":"agy-orch-1","rootConversationId":"agy-orch-1","cwd":`+strconvQuote(repo)+`,"hookEventName":"PostToolUse","toolCall":{"name":"read_file","args":{"Path":`+strconvQuote(filepath.Join(repo, "internal/app/main.go"))+`}},"result":`+strconvQuote(bigBody)+`}`,
			"post-tool-use",
		)
		if code != ok || errs != "" {
			t.Fatalf("agy product read: exit=%d out=%q err=%q", code, out, errs)
		}
		var ow agyPostToolUseOutput
		if err := json.Unmarshal([]byte(out), &ow); err != nil {
			t.Fatalf("decode agy overwriteResult %q: %v", out, err)
		}
		if strings.Contains(out, `"injectSteps"`) {
			t.Fatalf("agy PostToolUse must not emit injectSteps: %q", out)
		}
		if !strings.HasPrefix(ow.OverwriteResult, bigBody+"\n\n") || !strings.Contains(ow.OverwriteResult, "Orchestrator advisory") {
			t.Fatalf("unexpected agy overwriteResult: %q", ow.OverwriteResult)
		}

		// Second product read in same turn stays silent ({}).
		code, out, errs = runHookWithHarnesses(t,
			`{"conversationId":"agy-orch-1","rootConversationId":"agy-orch-1","cwd":`+strconvQuote(repo)+`,"hookEventName":"PostToolUse","toolCall":{"name":"read_file","args":{"Path":"internal/app/other.go"}},"result":`+strconvQuote(bigBody)+`}`,
			"--format", "agy", "post-tool-use",
		)
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy second read: exit=%d out=%q err=%q", code, out, errs)
		}

		// Mid-turn user-prompt-submit with invocationNum > 0 must NOT reset counter.
		code, out, errs = runHookWithHarnesses(t,
			`{"conversationId":"agy-orch-1","rootConversationId":"agy-orch-1","cwd":`+strconvQuote(repo)+`,"hookEventName":"PreInvocation","invocationNum":1}`,
			"--format", "agy", "user-prompt-submit",
		)
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy mid-turn user-prompt-submit: exit=%d out=%q err=%q", code, out, errs)
		}
		code, out, errs = runHookWithHarnesses(t,
			`{"conversationId":"agy-orch-1","rootConversationId":"agy-orch-1","cwd":`+strconvQuote(repo)+`,"hookEventName":"PostToolUse","toolCall":{"name":"read_file","args":{"Path":"internal/app/still-same-turn.go"}},"result":`+strconvQuote(bigBody)+`}`,
			"--format", "agy", "post-tool-use",
		)
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy read after mid-turn PreInvocation num=1 should stay silent: exit=%d out=%q err=%q", code, out, errs)
		}

		// PreInvocation with invocationNum == 0 via session-start outside task worktree
		// resets the per-message counter and returns {} (never re-injects).
		code, out, errs = runHookWithHarnesses(t,
			`{"conversationId":"agy-orch-1","rootConversationId":"agy-orch-1","cwd":`+strconvQuote(repo)+`,"hookEventName":"PreInvocation","invocationNum":0}`,
			"--format", "agy", "session-start",
		)
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy PreInvocation num=0 reset: exit=%d out=%q err=%q", code, out, errs)
		}

		// After reset, another large product read triggers overwriteResult again.
		code, out, errs = runHookWithHarnesses(t,
			`{"conversationId":"agy-orch-1","rootConversationId":"agy-orch-1","cwd":`+strconvQuote(repo)+`,"hookEventName":"PostToolUse","toolCall":{"name":"read_file","args":{"Path":"internal/app/third.go"}},"result":`+strconvQuote(bigBody)+`}`,
			"--format", "agy", "post-tool-use",
		)
		if code != ok || errs != "" || !strings.Contains(out, `"overwriteResult"`) {
			t.Fatalf("agy read after PreInvocation num=0 reset: exit=%d out=%q err=%q", code, out, errs)
		}

		// When stdin omits "result", PostToolUse emits {} so tool output is never clobbered.
		code, out, errs = runHookWithHarnesses(t,
			`{"conversationId":"agy-orch-nores","rootConversationId":"agy-orch-nores","cwd":`+strconvQuote(repo)+`,"hookEventName":"PostToolUse","toolCall":{"name":"read_file","args":{"Path":"internal/app/nores.go"}},"bytes":500}`,
			"--format", "agy", "post-tool-use",
		)
		if code != ok || strings.TrimSpace(out) != "{}" || errs != "" {
			t.Fatalf("agy missing result must emit {}: exit=%d out=%q err=%q", code, out, errs)
		}
	})

	t.Run("codex post-tool-use and user-prompt-submit steer and reset", func(t *testing.T) {
		code, out, errs := runHookWithHarnesses(t,
			`{"session_id":"codex-orch-1","cwd":`+strconvQuote(repo)+`,"tool_name":"Read","tool_input":{"file_path":`+strconvQuote(filepath.Join(repo, "internal/app/main.go"))+`},"tool_response":`+strconvQuote(bigBody)+`}`,
			"--format", "codex", "post-tool-use",
		)
		if code != ok || errs != "" {
			t.Fatalf("codex product read: exit=%d out=%q err=%q", code, out, errs)
		}
		if msg := decodePostToolUseContext(t, out); !strings.Contains(msg, "Orchestrator advisory") {
			t.Errorf("unexpected codex nudge message: %q", msg)
		}

		// UserPromptSubmit resets cleanly and stays silent.
		code, out, errs = runHookWithHarnesses(t,
			`{"session_id":"codex-orch-1","cwd":`+strconvQuote(repo)+`}`,
			"--format", "codex", "user-prompt-submit",
		)
		if code != ok || out != "" || errs != "" {
			t.Fatalf("codex user-prompt-submit: exit=%d out=%q err=%q", code, out, errs)
		}
	})
}

func TestHookClaudeSessionStartDisablesLegacyPlugins(t *testing.T) {
	t.Setenv("CLAUDE_PLUGIN_ROOT", "")

	runClaudeStart := func(repoDir string, fn func(string) ([]string, error)) (int, string, string) {
		var out, errs bytes.Buffer
		c := &call{
			ctx: context.Background(),
			options: dispatch.Options{
				Now:    time.Now,
				Limits: dispatch.DefaultLimits(),
			},
			args:                 []string{"--format", "claude", "session-start"},
			stdin:                strings.NewReader(`{"cwd":` + strconvQuote(repoDir) + `}`),
			stdout:               &out,
			stderr:               &errs,
			disableLegacyPlugins: fn,
		}
		return c.hook(), out.String(), errs.String()
	}

	// 1. Non-Spindle repo (no .spindle.toml): never calls disableLegacyPlugins.
	plainRepo := t.TempDir()
	testutil.RunGit(t, plainRepo, "init", "-q", "-b", "main")
	testutil.RunGit(t, plainRepo, "-c", "user.name=Test", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "init")
	called := false
	code, out, errs := runClaudeStart(plainRepo, func(string) ([]string, error) {
		called = true
		return []string{"superpowers@official"}, nil
	})
	if code != ok || errs != "" || called || strings.Contains(out, "disabled conflicting legacy") {
		t.Fatalf("non-Spindle repo: code=%d called=%v out=%q errs=%q", code, called, out, errs)
	}

	// 2. Spindle-configured repo (.spindle.toml present): calls disableLegacyPlugins
	// with main checkout root and appends one-line note when plugins were disabled.
	spindleRepo := t.TempDir()
	testutil.RunGit(t, spindleRepo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(spindleRepo, ".spindle.toml"), []byte("max_tasks = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, spindleRepo, "add", ".spindle.toml")
	testutil.RunGit(t, spindleRepo, "-c", "user.name=Test", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")

	var gotRoot string
	code, out, errs = runClaudeStart(spindleRepo, func(root string) ([]string, error) {
		gotRoot = root
		return []string{"superpowers-custom@local", "superpowers@official"}, nil
	})
	if code != ok || errs != "" {
		t.Fatalf("Spindle repo first start: code=%d errs=%q", code, errs)
	}
	resolvedRepo, _ := filepath.EvalSymlinks(spindleRepo)
	resolvedGot, _ := filepath.EvalSymlinks(gotRoot)
	if resolvedGot != resolvedRepo {
		t.Errorf("disableLegacyPlugins root = %q, want %q", gotRoot, spindleRepo)
	}
	if !strings.Contains(out, "disabled conflicting legacy plugin(s) (superpowers-custom@local, superpowers@official) in .claude/settings.local.json") {
		t.Errorf("missing disabled note in SessionStart stdout:\n%s", out)
	}

	// 3. When nothing was newly disabled, no note is appended.
	code, out, errs = runClaudeStart(spindleRepo, func(string) ([]string, error) {
		return nil, nil
	})
	if code != ok || errs != "" || strings.Contains(out, "disabled conflicting legacy") {
		t.Fatalf("no-op run: code=%d errs=%q out=%q", code, errs, out)
	}

	// 4. I/O error in disableLegacyPlugins is best-effort and never crashes the hook.
	code, out, errs = runClaudeStart(spindleRepo, func(string) ([]string, error) {
		return nil, errors.New("disk read-only")
	})
	if code != ok || errs != "" || strings.Contains(out, "disabled conflicting legacy") {
		t.Fatalf("error run should fail open: code=%d errs=%q out=%q", code, errs, out)
	}

	// 5. Linked worktree outside a Spindle task targets the linked worktree root
	// so Claude Code & doctor in that worktree see .claude/settings.local.json;
	// inside a Spindle task worktree it targets mainRoot so task worktrees stay clean.
	linkedWt := filepath.Join(t.TempDir(), "user-wt")
	testutil.RunGit(t, spindleRepo, "worktree", "add", "--detach", linkedWt, "HEAD")

	gotRoot = ""
	code, _, errs = runClaudeStart(linkedWt, func(root string) ([]string, error) {
		gotRoot = root
		return nil, nil
	})
	if code != ok || errs != "" {
		t.Fatalf("linked worktree outside task: code=%d errs=%q", code, errs)
	}
	resolvedWt, _ := filepath.EvalSymlinks(linkedWt)
	resolvedGot, _ = filepath.EvalSymlinks(gotRoot)
	if resolvedGot != resolvedWt {
		t.Errorf("outside-task linked worktree target = %q, want %q", gotRoot, linkedWt)
	}

	// Add .spindle/attempt.json to turn linkedWt into a Spindle task worktree.
	taskWt := filepath.Join(t.TempDir(), "task-wt")
	testutil.RunGit(t, spindleRepo, "worktree", "add", "--detach", taskWt, "HEAD")
	if err := os.MkdirAll(filepath.Join(taskWt, workspace.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	attemptData, _ := json.Marshal(map[string]any{
		"task":    "demo-task",
		"attempt": 1,
		"harness": "claude-code",
		"role":    "builder",
		"nonce":   "nonce-1",
		"session": "sess-1",
	})
	if err := os.WriteFile(filepath.Join(taskWt, workspace.Dir, "attempt.json"), attemptData, 0o644); err != nil {
		t.Fatal(err)
	}
	gotRoot = ""
	var outBuf, errBuf bytes.Buffer
	cTask := &call{
		ctx: context.Background(),
		options: dispatch.Options{
			Harnesses: map[string]session.Harness{claude.Name: claude.New()},
			Now:       time.Now,
			Limits:    dispatch.DefaultLimits(),
		},
		args:   []string{"--format", "claude", "session-start"},
		stdin:  strings.NewReader(`{"cwd":` + strconvQuote(taskWt) + `,"session_id":"sess-1"}`),
		stdout: &outBuf,
		stderr: &errBuf,
		disableLegacyPlugins: func(root string) ([]string, error) {
			gotRoot = root
			return nil, nil
		},
	}
	if code := cTask.hook(); code != inTask || errBuf.String() != "" {
		t.Fatalf("in-task worktree: code=%d errs=%q", code, errBuf.String())
	}
	resolvedGot, _ = filepath.EvalSymlinks(gotRoot)
	if resolvedGot != resolvedRepo {
		t.Errorf("in-task worktree target = %q, want mainRoot %q", gotRoot, spindleRepo)
	}
}

func TestHookAgySessionStartDisablesLegacyPlugins(t *testing.T) {
	runAgyStart := func(repoDir, payload string, fn func() ([]string, error)) (int, string, string) {
		var out, errs bytes.Buffer
		c := &call{
			ctx: context.Background(),
			options: dispatch.Options{
				Harnesses: map[string]session.Harness{agy.Name: agy.New()},
				Now:       time.Now,
				Limits:    dispatch.DefaultLimits(),
			},
			args:                    []string{"--format", "agy", "session-start"},
			stdin:                   strings.NewReader(payload),
			stdout:                  &out,
			stderr:                  &errs,
			disableAgyLegacyPlugins: fn,
		}
		return c.hook(), out.String(), errs.String()
	}

	// Non-Spindle repo: never calls disableAgyLegacyPlugins.
	plainRepo := t.TempDir()
	testutil.RunGit(t, plainRepo, "init", "-q", "-b", "main")
	testutil.RunGit(t, plainRepo, "-c", "user.name=Test", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "init")
	called := false
	code, out, errs := runAgyStart(plainRepo, `{"conversationId":"c1","hookEventName":"SessionStart","cwd":`+strconvQuote(plainRepo)+`}`, func() ([]string, error) {
		called = true
		return []string{"superpowers-custom"}, nil
	})
	if code != ok || errs != "" || called || strings.TrimSpace(out) != "{}" {
		t.Fatalf("non-Spindle agy start: code=%d called=%v out=%q errs=%q", code, called, out, errs)
	}

	// Spindle-configured repo: SessionStart disables legacy agy plugins and appends note.
	spindleRepo := t.TempDir()
	testutil.RunGit(t, spindleRepo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(spindleRepo, ".spindle.toml"), []byte("max_tasks = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, spindleRepo, "add", ".spindle.toml")
	testutil.RunGit(t, spindleRepo, "-c", "user.name=Test", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")

	code, out, errs = runAgyStart(spindleRepo, `{"conversationId":"c1","hookEventName":"SessionStart","cwd":`+strconvQuote(spindleRepo)+`}`, func() ([]string, error) {
		return []string{"superpowers", "superpowers-custom"}, nil
	})
	if code != ok || errs != "" {
		t.Fatalf("Spindle agy start: code=%d errs=%q", code, errs)
	}
	var inj agyInjectOutput
	if err := json.Unmarshal([]byte(out), &inj); err != nil || len(inj.InjectSteps) != 1 {
		t.Fatalf("decode agy output %q: err=%v", out, err)
	}
	if !strings.Contains(inj.InjectSteps[0].SystemMessage.SystemMessage, "disabled conflicting legacy agy plugin(s) (superpowers, superpowers-custom)") {
		t.Errorf("missing agy disabled note in:\n%s", inj.InjectSteps[0].SystemMessage.SystemMessage)
	}

	// PreInvocation and subagents do NOT invoke disableAgyLegacyPlugins.
	called = false
	for _, payload := range []string{
		`{"conversationId":"c1","hookEventName":"PreInvocation","invocationNum":0,"cwd":` + strconvQuote(spindleRepo) + `}`,
		`{"conversationId":"child","rootConversationId":"root","hookEventName":"SessionStart","cwd":` + strconvQuote(spindleRepo) + `}`,
	} {
		code, out, errs = runAgyStart(spindleRepo, payload, func() ([]string, error) {
			called = true
			return []string{"superpowers"}, nil
		})
		if code != ok || errs != "" || called || strings.TrimSpace(out) != "{}" {
			t.Fatalf("unexpected call for %s: code=%d called=%v out=%q errs=%q", payload, code, called, out, errs)
		}
	}

	// Errors fail open cleanly.
	code, _, errs = runAgyStart(spindleRepo, `{"conversationId":"c1","hookEventName":"SessionStart","cwd":`+strconvQuote(spindleRepo)+`}`, func() ([]string, error) {
		return nil, errors.New("agy crashed")
	})
	if code != ok || errs != "" {
		t.Fatalf("agy error did not fail open: code=%d errs=%q", code, errs)
	}
}
