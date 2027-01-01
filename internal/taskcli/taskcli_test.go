package taskcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/nudge"
	"github.com/stanlrt/spindle/internal/testutil"
)

// runHere runs a command in the present folder.
func runHere(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	options := func() dispatch.Options { return dispatch.Options{Now: time.Now, Limits: dispatch.DefaultLimits()} }
	for _, c := range Commands(options) {
		if c.Name == args[0] {
			code := c.Run(context.Background(), args[1:], &out, &errs)
			return code, out.String(), errs.String()
		}
	}
	t.Fatalf("no command %s", args[0])
	return 0, "", ""
}

// words splits a line of the shell, whose only quotes are double.
func words(line string) []string {
	var out []string
	for i, part := range strings.Split(line, `"`) {
		if i%2 == 1 {
			out = append(out, part)
		} else {
			out = append(out, strings.Fields(part)...)
		}
	}
	return out
}

// Every refusal lists commands. Each one must be typed like that.
func TestEveryListedCommandIsUnderstood(t *testing.T) {
	t.Chdir(t.TempDir()) // in no repository, so a command ends after its arguments
	lines := map[string]bool{addUsage: true, finishUsage: true, blockUsage: true, replyUsage: true, approveUsage: true, reopenUsage: true, cancelUsage: true}
	states := []lifecycle.State{lifecycle.Planned, lifecycle.Starting, lifecycle.Building, lifecycle.Checking, lifecycle.Reviewing, lifecycle.MergeReady, lifecycle.Merging, lifecycle.Blocked, lifecycle.Done, lifecycle.Cancelled}
	for _, state := range states {
		for _, by := range []lifecycle.Role{lifecycle.User, lifecycle.Builder} {
			r := lifecycle.Record{Task: "export-csv", State: state, Kept: "a worktree", Accepted: "c1", LandingPart: "p1"}
			for _, line := range lifecycle.ValidCommands(r, by, lifecycle.Situation{HasApproved: true}) {
				lines[line] = true
			}
		}
	}
	for line := range lines {
		args := words(strings.NewReplacer("[", "", "]", "", "...", "").Replace(line))[1:]
		if args[0] == "status" {
			continue
		}
		code, _, stderr := runHere(t, args...)
		if code != failed || strings.Contains(stderr, "usage:") || !strings.Contains(stderr, "not a git repository") {
			t.Errorf("%s: exit %d, %s", line, code, stderr)
		}
	}
}

func TestWrongUsage(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct{ line, want, forbid string }{
		{`serve now`, "takes no arguments", ""},
		{`serve --bogus`, "-bogus", "put -- before"},
		{`serve --max-tasks 0`, "1 or more", ""},
		{`serve --max-tasks`, "needs an argument", "put -- before"},
		{`task`, "needs a command", ""},
		{`task bogus a`, "no command task bogus", ""},
		{`task approve`, "the id of one task", ""},
		{`task approve a b`, "the id of one task", ""},
		{`task reopen`, "needs <id>/<name> and a reason", ""},
		{`task reopen a/p1`, "needs a reason in quotes", ""},
		{`task reopen a "reason"`, "needs a condition as <id>/<name>", ""},
		{`task reopen a/p1 " "`, "needs a non-empty reason", ""},
		{`task reopen a/p1 x y`, "put the reason in quotes", ""},
		{`task add`, "needs a folder", ""},
		{`task add a --force`, "-force", "put -- before"},
		{`task reply`, "needs the id", ""},
		{`task reply a use tabs`, "put it in quotes", ""},
		{`task reply a "-1 is wrong"`, "put -- before", ""},
		{`task cancel`, "the id of one task", ""},
		{`task cancel a b`, "the id of one task", ""},
		{`task cancel --bogus`, "-bogus", "put -- before"},
		{`task finish`, "needs a report", ""},
		{`task finish --bogus`, "-bogus", "put -- before"},
		{`task finish --report a b`, "only the report", ""},
		{`task finish --report -- --bogus`, "-bogus", "only the report"},
		{`task block`, "needs a reason", ""},
		{`task block "-bad"`, "put -- before", ""},
		{`task block a b`, "put it in quotes", ""},
	} {
		code, stdout, stderr := runHere(t, words(tc.line)...)
		if code != refused || stdout != "" || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, "usage: spindle ") {
			t.Errorf("%s: exit %d, %q, %q", tc.line, code, stdout, stderr)
		}
		if tc.forbid != "" && strings.Contains(stderr, tc.forbid) {
			t.Errorf("%s should not contain %q:\n%s", tc.line, tc.forbid, stderr)
		}
	}
	// "--" as the value of --report is NOT the end-of-flags separator, so --help still parses as help.
	if code, stdout, stderr := runHere(t, "task", "finish", "--report", "--", "--help"); code != ok || !strings.HasPrefix(stdout, "usage: spindle task finish") || stderr != "" {
		t.Errorf("finish --report -- --help: exit %d, %q, %q", code, stdout, stderr)
	}
	// "--" after a boolean flag IS the end-of-flags separator, so --help is the reply text.
	if code, _, stderr := runHere(t, "task", "reply", "a", "--fresh", "--", "--help"); code != failed || strings.Contains(stderr, "usage:") {
		t.Errorf("reply a --fresh -- --help: exit %d, %s", code, stderr)
	}
	if code, _, stderr := runHere(t, "task", "reply", "a", "--", "-1 is wrong"); code != failed || strings.Contains(stderr, "usage:") {
		t.Errorf("a text after --: exit %d, %s", code, stderr)
	}
	for _, line := range []string{"serve -h", "task --help", "task add -h", "hook -h"} {
		if code, stdout, stderr := runHere(t, words(line)...); code != ok || !strings.HasPrefix(stdout, "usage: spindle ") || stderr != "" {
			t.Errorf("%s: exit %d, %q, %q", line, code, stdout, stderr)
		}
	}
	// refuse with no valid commands prints no empty "valid now:" block.
	var out, errs bytes.Buffer
	c := &call{stdout: &out, stderr: &errs}
	if code := c.refuse("blocked"); code != refused || errs.String() != "refused: blocked\n" {
		t.Errorf("empty valid refuse: exit %d, %q", code, errs.String())
	}
}

func TestStatusHelpAndLinesClock(t *testing.T) {
	cmd := Status(func() dispatch.Options { return dispatch.Options{Now: time.Now} })
	for _, flag := range []string{"-h", "--help"} {
		var out, errs bytes.Buffer
		if code := cmd.Run(context.Background(), []string{flag}, &out, &errs); code != ok || errs.String() != "" ||
			!strings.Contains(out.String(), "spindle status [<id>]") {
			t.Errorf("status %s: exit %d, %q, %q", flag, code, out.String(), errs.String())
		}
	}

	var buf bytes.Buffer
	fixed := time.Date(2026, 12, 30, 9, 8, 7, 0, time.UTC)
	l := &lines{now: func() time.Time { return fixed }}
	l.write(&buf, "hello")
	if got := buf.String(); got != "09:08:07  hello\n" {
		t.Errorf("lines.write with custom clock = %q, want %q", got, "09:08:07  hello\n")
	}
}

func TestTellWritesOneLine(t *testing.T) {
	for _, tc := range []struct {
		h    lifecycle.Happening
		want string
	}{
		{lifecycle.Happening{Task: "a", Event: lifecycle.EventSessionSeen, From: lifecycle.Starting, To: lifecycle.Building}, "a: the session began to work"},
		{lifecycle.Happening{Task: "a", Event: lifecycle.EventBlock, Text: "tabs\nor spaces?", From: lifecycle.Building, To: lifecycle.Blocked},
			"a: the agent asked: tabs or spaces? (waits for you: spindle status a)"},
		{lifecycle.Happening{Task: "a\x1b[31m\u202e", Event: lifecycle.EventBlock, Text: "hi", From: lifecycle.Building, To: lifecycle.Blocked},
			"a: the agent asked: hi (waits for you: spindle status a)"},
		{lifecycle.Happening{Task: "a", Text: "is cleaned up"}, "a: is cleaned up"},
		{lifecycle.Happening{Task: "a", Text: strings.Repeat("é", longest+1)}, "a: " + strings.Repeat("é", longest) + "..."},
	} {
		if got := tell(tc.h); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestHookPreToolUseAndExtractCommand(t *testing.T) {
	if got := extractHookCommand([]byte(`{"tool_input":{"command":"spindle task approve a"}}`)); got != "spindle task approve a" {
		t.Errorf("extractHookCommand tool_input = %q", got)
	}
	if got := extractHookCommand([]byte(`{"command":"spindle gate approve x"}`)); got != "spindle gate approve x" {
		t.Errorf("extractHookCommand top-level = %q", got)
	}
	if got := extractHookCommand([]byte(`not json`)); got != "" {
		t.Errorf("extractHookCommand bad json = %q", got)
	}
	// Outside a git repo, `spindle hook pre-tool-use` succeeds cleanly (exit 0).
	t.Chdir(t.TempDir())
	code, _, stderr := runHere(t, "hook", "pre-tool-use")
	if code != ok || stderr != "" {
		t.Errorf("hook pre-tool-use outside repo: exit %d, stderr=%q", code, stderr)
	}
}

func TestTaskApproveGateRefusal(t *testing.T) {
	// Empty gate name after gate/ is refused with usage exit code 2.
	dir := t.TempDir()
	t.Chdir(dir)
	code, _, stderr := runHere(t, "task", "approve", "gate/")
	if code != refused || !strings.Contains(stderr, "cannot be empty") {
		t.Errorf("task approve gate/: exit=%d stderr=%q, want exit 2", code, stderr)
	}
}

func runHookWithStdin(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	c := &call{
		ctx:     context.Background(),
		options: dispatch.Options{Now: time.Now, Limits: dispatch.DefaultLimits()},
		args:    args,
		stdin:   strings.NewReader(stdin),
		stdout:  &out,
		stderr:  &errs,
	}
	return c.hook(), out.String(), errs.String()
}

func initNudgeRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q", "-b", "main")
	return dir
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func decodePostToolUseContext(t *testing.T, stdout string) string {
	t.Helper()
	var out postToolUseOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode PostToolUse JSON %q: %v", stdout, err)
	}
	if out.HookSpecificOutput.HookEventName != "PostToolUse" {
		t.Fatalf("hookEventName = %q, want PostToolUse", out.HookSpecificOutput.HookEventName)
	}
	return out.HookSpecificOutput.AdditionalContext
}

func TestHookNudgeOrchestratorReadAndReset(t *testing.T) {
	t.Setenv(nudgeTokensEnv, "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("SPINDLE_ROLE", "")
	repo := initNudgeRepo(t)
	writeTestFile(t, filepath.Join(repo, ".spindle.toml"), "[profiles.big]\nnudge_tokens = 100\n")

	bigBody := strings.Repeat("a", 500) // 125 tokens (> 100)

	// 1. Reading docs/spindle/** does NOT count or trigger a nudge.
	code, out, errs := runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":%q},"tool_response":{"type":"text","file":{"content":%q}}}`,
		repo, filepath.Join(repo, "docs/spindle/tasks/demo/spec.md"), bigBody,
	), "post-tool-use")
	if code != ok || out != "" || errs != "" {
		t.Fatalf("docs/spindle read: exit=%d out=%q err=%q", code, out, errs)
	}

	// 2. Running `spindle status` via Bash does NOT count or trigger a nudge.
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-1","cwd":%q,"tool_name":"Bash","tool_input":{"command":"spindle status"},"tool_response":{"stdout":%q,"stderr":""}}`,
		repo, bigBody,
	), "post-tool-use")
	if code != ok || out != "" || errs != "" {
		t.Fatalf("spindle status bash: exit=%d out=%q err=%q", code, out, errs)
	}

	// 3. Reading product code exceeding nudge_tokens triggers advisory once (exit 0).
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":%q},"tool_response":%q}`,
		repo, filepath.Join(repo, "internal/app/main.go"), bigBody,
	), "post-tool-use")
	if code != ok || errs != "" {
		t.Fatalf("product read: exit=%d err=%q", code, errs)
	}
	msg := decodePostToolUseContext(t, out)
	if !strings.Contains(msg, "Orchestrator advisory") || !strings.Contains(msg, "subagent") {
		t.Errorf("unexpected read nudge message: %q", msg)
	}

	// 4. Subsequent product read in the same user message does NOT re-nudge.
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"internal/app/other.go"},"tool_response":%q}`,
		repo, bigBody,
	), "post-tool-use")
	if code != ok || out != "" || errs != "" {
		t.Fatalf("second product read in same message: exit=%d out=%q err=%q", code, out, errs)
	}

	// 5. Delegating via Agent marks delegated_after_nudge.
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-1","cwd":%q,"tool_name":"Agent","tool_input":{"prompt":"inspect foo"}}`,
		repo,
	), "post-tool-use")
	if code != ok || out != "" || errs != "" {
		t.Fatalf("agent delegation: exit=%d out=%q err=%q", code, out, errs)
	}

	// 6. user-prompt-submit resets counters and records delegation outcome.
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(`{"session_id":"orch-1","cwd":%q}`, repo), "user-prompt-submit")
	if code != ok || out != "" || errs != "" {
		t.Fatalf("user-prompt-submit: exit=%d out=%q err=%q", code, out, errs)
	}

	store := nudge.OpenStore(filepath.Join(repo, ".git", "spindle"), 0)
	events, err := store.Events()
	if err != nil {
		t.Fatalf("read events: %v", err)
	}
	m := nudge.Summarize(events)
	if m.ReadNudges != 1 || m.DelegatedAfterNudge != 1 || m.DelegationRate != 1.0 {
		t.Errorf("metrics = %+v, want 1 read nudge, 1 delegated, rate 1.0", m)
	}
	var sawOutcome bool
	for _, ev := range events {
		if ev.Kind == nudge.EventNudgeOutcome && ev.Delegated != nil && *ev.Delegated {
			sawOutcome = true
		}
	}
	if !sawOutcome {
		t.Errorf("expected nudge_outcome with delegated=true in %+v", events)
	}

	// 7. After reset, reading product code above threshold nudges again once.
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-1","cwd":%q,"tool_name":"Bash","tool_input":{"command":"cat internal/app/main.go"},"tool_response":%q}`,
		repo, bigBody,
	), "post-tool-use")
	if code != ok || errs != "" || decodePostToolUseContext(t, out) == "" {
		t.Fatalf("post-reset read nudge: exit=%d out=%q err=%q", code, out, errs)
	}
}

func TestHookNudgeOrchestratorEditReminder(t *testing.T) {
	t.Setenv(nudgeTokensEnv, "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("SPINDLE_ROLE", "")
	repo := initNudgeRepo(t)

	// Editing .spindle/drafts/... and docs/spindle/... does NOT trigger reminder.
	for _, p := range []string{".spindle/drafts/t1/task.toml", "docs/spindle/tasks/t1/spec.md"} {
		code, out, errs := runHookWithStdin(t, fmt.Sprintf(
			`{"session_id":"orch-edit","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":%q}}`,
			repo, p,
		), "post-tool-use")
		if code != ok || out != "" || errs != "" {
			t.Fatalf("edit %s: exit=%d out=%q err=%q", p, code, out, errs)
		}
	}

	// Editing product code triggers edit reminder once per message (exit 0).
	code, out, errs := runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-edit","cwd":%q,"tool_name":"Write","tool_input":{"file_path":%q}}`,
		repo, filepath.Join(repo, "internal/app/service.go"),
	), "post-tool-use")
	if code != ok || errs != "" {
		t.Fatalf("product edit: exit=%d err=%q", code, errs)
	}
	msg := decodePostToolUseContext(t, out)
	if !strings.Contains(msg, "internal/app/service.go") || !strings.Contains(msg, "product code") {
		t.Errorf("unexpected edit reminder: %q", msg)
	}

	// Second product edit in same message does NOT remind again.
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-edit","cwd":%q,"tool_name":"MultiEdit","tool_input":{"file_path":"internal/app/other.go"}}`,
		repo,
	), "post-tool-use")
	if code != ok || out != "" || errs != "" {
		t.Fatalf("second product edit: exit=%d out=%q err=%q", code, out, errs)
	}

	// Reset via user-prompt-submit re-enables edit reminder on next message.
	code, _, _ = runHookWithStdin(t, fmt.Sprintf(`{"session_id":"orch-edit","cwd":%q}`, repo), "user-prompt-submit")
	if code != ok {
		t.Fatalf("user-prompt-submit exit=%d", code)
	}
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"orch-edit","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"internal/app/other.go"}}`,
		repo,
	), "post-tool-use")
	if code != ok || errs != "" || !strings.Contains(decodePostToolUseContext(t, out), "internal/app/other.go") {
		t.Fatalf("post-reset product edit: exit=%d out=%q err=%q", code, out, errs)
	}
}

func TestHookNudgeBuilderAndReviewerSuppressed(t *testing.T) {
	t.Setenv(nudgeTokensEnv, "50")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("SPINDLE_ROLE", "")
	bigBody := strings.Repeat("b", 400)

	for _, role := range []string{"builder", "reviewer"} {
		t.Run(role, func(t *testing.T) {
			repo := initNudgeRepo(t)
			writeTestFile(t, filepath.Join(repo, ".spindle/attempt.json"),
				fmt.Sprintf(`{"task":"alpha","attempt":1,"harness":"claude-code","role":%q,"nonce":"n1"}`, role))
			subDir := filepath.Join(repo, "sub", "dir")
			if err := os.MkdirAll(subDir, 0o755); err != nil {
				t.Fatal(err)
			}

			for _, cwd := range []string{repo, subDir} {
				code, out, errs := runHookWithStdin(t, fmt.Sprintf(
					`{"session_id":"worker-1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"internal/app/main.go"},"tool_response":%q}`,
					cwd, bigBody,
				), "post-tool-use")
				if code != ok || out != "" || errs != "" {
					t.Errorf("%s read in %s: exit=%d out=%q err=%q", role, cwd, code, out, errs)
				}

				code, out, errs = runHookWithStdin(t, fmt.Sprintf(
					`{"session_id":"worker-1","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"internal/app/main.go"}}`,
					cwd,
				), "post-tool-use")
				if code != ok || out != "" || errs != "" {
					t.Errorf("%s edit in %s: exit=%d out=%q err=%q", role, cwd, code, out, errs)
				}
			}

			events, err := nudge.OpenStore(filepath.Join(repo, ".git", "spindle"), 0).Events()
			if err != nil {
				t.Fatalf("events: %v", err)
			}
			if len(events) != 0 {
				t.Errorf("%s recorded %d events, want 0", role, len(events))
			}
		})
	}

	t.Run("SPINDLE_ROLE env suppresses nudges even without attempt.json", func(t *testing.T) {
		for _, role := range []string{"builder", "reviewer"} {
			t.Setenv("SPINDLE_ROLE", role)
			repo := initNudgeRepo(t)
			code, out, errs := runHookWithStdin(t, fmt.Sprintf(
				`{"session_id":"env-worker","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"main.go"},"tool_response":%q}`,
				repo, bigBody,
			), "post-tool-use")
			if code != ok || out != "" || errs != "" {
				t.Errorf("SPINDLE_ROLE=%s read: exit=%d out=%q err=%q", role, code, out, errs)
			}
		}
	})

	t.Run("submodule inside builder worktree inherits builder suppression", func(t *testing.T) {
		t.Setenv("SPINDLE_ROLE", "")
		parent := initNudgeRepo(t)
		subOrigin := initNudgeRepo(t)
		writeTestFile(t, filepath.Join(subOrigin, "lib.go"), "package lib\n")
		testutil.RunGit(t, subOrigin, "add", "lib.go")
		testutil.RunGit(t, subOrigin, "commit", "-q", "-m", "init sub")

		testutil.RunGit(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", "-q", subOrigin, "deps/sub")
		writeTestFile(t, filepath.Join(parent, ".spindle/attempt.json"),
			`{"task":"alpha","attempt":1,"harness":"claude-code","role":"builder","nonce":"n1"}`)

		subCwd := filepath.Join(parent, "deps", "sub")
		code, out, errs := runHookWithStdin(t, fmt.Sprintf(
			`{"session_id":"sub-worker","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"lib.go"},"tool_response":%q}`,
			subCwd, bigBody,
		), "post-tool-use")
		if code != ok || out != "" || errs != "" {
			t.Errorf("submodule builder read: exit=%d out=%q err=%q", code, out, errs)
		}
		code, out, errs = runHookWithStdin(t, fmt.Sprintf(
			`{"session_id":"sub-worker","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"lib.go"}}`,
			subCwd,
		), "post-tool-use")
		if code != ok || out != "" || errs != "" {
			t.Errorf("submodule builder edit: exit=%d out=%q err=%q", code, out, errs)
		}
	})
}

func TestHookNudgeRelativePathsFromSubdirectoryCwd(t *testing.T) {
	t.Setenv(nudgeTokensEnv, "50")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("SPINDLE_ROLE", "")
	repo := initNudgeRepo(t)
	docsDir := filepath.Join(repo, "docs", "spindle")
	appDir := filepath.Join(repo, "internal", "app")
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bigBody := strings.Repeat("r", 400)

	// 1. Relative path from <repo>/docs/spindle -> docs/spindle/tasks/demo/spec.md (excluded!).
	code, out, errs := runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"rel-1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"tasks/demo/spec.md"},"tool_response":%q}`,
		docsDir, bigBody,
	), "post-tool-use")
	if code != ok || out != "" || errs != "" {
		t.Fatalf("relative read in docs/spindle: exit=%d out=%q err=%q", code, out, errs)
	}
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"rel-1","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"tasks/demo/spec.md"}}`,
		docsDir,
	), "post-tool-use")
	if code != ok || out != "" || errs != "" {
		t.Fatalf("relative edit in docs/spindle: exit=%d out=%q err=%q", code, out, errs)
	}

	// 2. Glob/Grep with omitted path while cwd is <repo>/docs/spindle (excluded!).
	for _, tool := range []string{"Glob", "Grep"} {
		code, out, errs = runHookWithStdin(t, fmt.Sprintf(
			`{"session_id":"rel-1","cwd":%q,"tool_name":%q,"tool_input":{"pattern":"*.md"},"tool_response":%q}`,
			docsDir, tool, bigBody,
		), "post-tool-use")
		if code != ok || out != "" || errs != "" {
			t.Fatalf("%s without path in docs/spindle: exit=%d out=%q err=%q", tool, code, out, errs)
		}
	}

	// 3. Relative path "docs/spindle/foo.go" from <repo>/internal/app resolves to
	// internal/app/docs/spindle/foo.go (product code, NOT excluded!).
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"rel-1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"docs/spindle/foo.go"},"tool_response":%q}`,
		appDir, bigBody,
	), "post-tool-use")
	if code != ok || errs != "" || !strings.Contains(decodePostToolUseContext(t, out), "Orchestrator advisory") {
		t.Fatalf("relative read in internal/app: exit=%d out=%q err=%q", code, out, errs)
	}
	code, out, errs = runHookWithStdin(t, fmt.Sprintf(
		`{"session_id":"rel-1","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"docs/spindle/foo.go"}}`,
		appDir,
	), "post-tool-use")
	if code != ok || errs != "" || !strings.Contains(decodePostToolUseContext(t, out), "internal/app/docs/spindle/foo.go") {
		t.Fatalf("relative edit in internal/app: exit=%d out=%q err=%q", code, out, errs)
	}
}

func TestHookNudgeSubagentDisabledAndFailOpen(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("SPINDLE_ROLE", "")
	bigBody := strings.Repeat("c", 400)

	t.Run("subagent agent_id is ignored", func(t *testing.T) {
		t.Setenv(nudgeTokensEnv, "50")
		repo := initNudgeRepo(t)
		code, out, errs := runHookWithStdin(t, fmt.Sprintf(
			`{"session_id":"orch-sub","agent_id":"sub-1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"main.go"},"tool_response":%q}`,
			repo, bigBody,
		), "post-tool-use")
		if code != ok || out != "" || errs != "" {
			t.Errorf("subagent read: exit=%d out=%q err=%q", code, out, errs)
		}
	})

	t.Run("nudge_tokens=0 disables nudges", func(t *testing.T) {
		t.Setenv(nudgeTokensEnv, "")
		repo := initNudgeRepo(t)
		writeTestFile(t, filepath.Join(repo, ".spindle.toml"), "[profiles.big]\nnudge_tokens = 0\n")
		code, out, errs := runHookWithStdin(t, fmt.Sprintf(
			`{"session_id":"orch-off","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"main.go"},"tool_response":%q}`,
			repo, bigBody,
		), "post-tool-use")
		if code != ok || out != "" || errs != "" {
			t.Errorf("nudge_tokens=0 read: exit=%d out=%q err=%q", code, out, errs)
		}
	})

	t.Run("small profile disables orchestrator nudges by default", func(t *testing.T) {
		t.Setenv(nudgeTokensEnv, "")
		repo := initNudgeRepo(t)
		writeTestFile(t, filepath.Join(repo, ".spindle.toml"), "profile = \"small\"\n\n[profiles.small]\nexecutor = \"small\"\n")
		code, out, errs := runHookWithStdin(t, fmt.Sprintf(
			`{"session_id":"orch-small","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"main.go"},"tool_response":%q}`,
			repo, bigBody,
		), "post-tool-use")
		if code != ok || out != "" || errs != "" {
			t.Errorf("small profile read: exit=%d out=%q err=%q", code, out, errs)
		}
	})

	t.Run("fail open on malformed JSON, empty session, and outside git repo", func(t *testing.T) {
		t.Setenv(nudgeTokensEnv, "50")
		nonRepo := t.TempDir()
		t.Chdir(nonRepo)
		for _, ev := range []string{"post-tool-use", "user-prompt-submit"} {
			for _, payload := range []string{"", "{bad json", `{"tool_name":"Read"}`, fmt.Sprintf(`{"session_id":"s1","cwd":%q,"tool_name":"Read","tool_input":{"file_path":"main.go"},"tool_response":%q}`, nonRepo, bigBody)} {
				code, out, errs := runHookWithStdin(t, payload, ev)
				if code != ok || out != "" || errs != "" {
					t.Errorf("%s payload=%q: exit=%d out=%q err=%q", ev, payload, code, out, errs)
				}
			}
		}
	})
}

func TestObservationFromPayload(t *testing.T) {
	cases := []struct {
		name        string
		payload     string
		wantOK      bool
		wantKind    nudge.ObservationKind
		wantPath    string
		wantCmd     string
		wantContent string
	}{
		{
			name:        "Read with string response",
			payload:     `{"tool_name":"Read","tool_input":{"file_path":"pkg/a.go"},"tool_response":"package a"}`,
			wantOK:      true,
			wantKind:    nudge.ObsRead,
			wantPath:    "pkg/a.go",
			wantContent: "package a",
		},
		{
			name:        "Glob with object response",
			payload:     `{"tool_name":"Glob","tool_input":{"path":"pkg"},"tool_response":{"filenames":["pkg/a.go","pkg/b.go"]}}`,
			wantOK:      true,
			wantKind:    nudge.ObsRead,
			wantPath:    "pkg",
			wantContent: "pkg/a.go\npkg/b.go",
		},
		{
			name:        "Grep",
			payload:     `{"tool_name":"Grep","tool_input":{"path":"internal"},"tool_response":{"content":"hit"}}`,
			wantOK:      true,
			wantKind:    nudge.ObsRead,
			wantPath:    "internal",
			wantContent: "hit",
		},
		{
			name:        "Bash",
			payload:     `{"tool_name":"Bash","tool_input":{"command":"git status"},"tool_response":{"stdout":"clean","stderr":""}}`,
			wantOK:      true,
			wantKind:    nudge.ObsCommand,
			wantCmd:     "git status",
			wantContent: "clean",
		},
		{
			name:        "WebFetch",
			payload:     `{"tool_name":"WebFetch","tool_response":{"result":"<html>body</html>"}}`,
			wantOK:      true,
			wantKind:    nudge.ObsWeb,
			wantContent: "<html>body</html>",
		},
		{
			name:        "WebSearch",
			payload:     `{"tool_name":"WebSearch","tool_response":"search results"}`,
			wantOK:      true,
			wantKind:    nudge.ObsWeb,
			wantContent: "search results",
		},
		{
			name:     "Edit",
			payload:  `{"tool_name":"Edit","tool_input":{"file_path":"cmd/main.go"}}`,
			wantOK:   true,
			wantKind: nudge.ObsEdit,
			wantPath: "cmd/main.go",
		},
		{
			name:     "Write",
			payload:  `{"tool_name":"Write","tool_input":{"file_path":"cmd/new.go"}}`,
			wantOK:   true,
			wantKind: nudge.ObsEdit,
			wantPath: "cmd/new.go",
		},
		{
			name:     "MultiEdit",
			payload:  `{"tool_name":"MultiEdit","tool_input":{"file_path":"cmd/multi.go"}}`,
			wantOK:   true,
			wantKind: nudge.ObsEdit,
			wantPath: "cmd/multi.go",
		},
		{
			name:     "NotebookEdit",
			payload:  `{"tool_name":"NotebookEdit","tool_input":{"notebook_path":"notebooks/analysis.ipynb"}}`,
			wantOK:   true,
			wantKind: nudge.ObsEdit,
			wantPath: "notebooks/analysis.ipynb",
		},
		{
			name:     "Agent",
			payload:  `{"tool_name":"Agent"}`,
			wantOK:   true,
			wantKind: nudge.ObsDelegate,
		},
		{
			name:     "Task",
			payload:  `{"tool_name":"Task"}`,
			wantOK:   true,
			wantKind: nudge.ObsDelegate,
		},
		{
			name:    "Unknown tool",
			payload: `{"tool_name":"AskUserQuestion"}`,
			wantOK:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var doc nudgeHookPayload
			if err := json.Unmarshal([]byte(tc.payload), &doc); err != nil {
				t.Fatal(err)
			}
			obs, ok := observationFromPayload(doc)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if obs.Kind != tc.wantKind || obs.Path != tc.wantPath || obs.Command != tc.wantCmd || obs.Content != tc.wantContent {
				t.Errorf("obs = %+v, want kind=%q path=%q cmd=%q content=%q", obs, tc.wantKind, tc.wantPath, tc.wantCmd, tc.wantContent)
			}
		})
	}
}

func TestStatusShowsPluginWarningsOnIdleRepo(t *testing.T) {
	remote := t.TempDir()
	testutil.RunGit(t, remote, "init", "-q", "--bare", "-b", "main")

	repo := initNudgeRepo(t)
	testutil.RunGit(t, repo, "config", "user.name", "Test User")
	testutil.RunGit(t, repo, "config", "user.email", "test@example.com")
	testutil.RunGit(t, repo, "remote", "add", "origin", remote)

	plugDir := t.TempDir()
	writeTestFile(t, filepath.Join(plugDir, "needs-browser", "plugin.toml"), `name = "needs-browser"
version = "0.1.0"
api_version = 1
description = "needs browser capability"
matches = ["**/*.html"]
requires = ["browser"]
`)

	ctrl := fmt.Sprintf("max_tasks = 2\n\n[plugins]\ndirs = [%q]\n", filepath.ToSlash(plugDir))
	writeTestFile(t, filepath.Join(repo, ".spindle.toml"), ctrl)
	testutil.RunGit(t, repo, "add", ".spindle.toml")
	testutil.RunGit(t, repo, "commit", "-q", "-m", "add control")
	testutil.RunGit(t, repo, "push", "-q", "-u", "origin", "main")
	testutil.RunGit(t, repo, "remote", "set-head", "origin", "--auto")

	t.Chdir(repo)

	cmd := Status(func() dispatch.Options {
		return dispatch.Options{Now: time.Now, Limits: dispatch.DefaultLimits()}
	})

	var out, errs bytes.Buffer
	code := cmd.Run(context.Background(), nil, &out, &errs)
	if code != ok || errs.String() != "" {
		t.Fatalf("status on idle repo with plugin warnings: code=%d stderr=%q stdout=%q", code, errs.String(), out.String())
	}
	for _, want := range []string{"warnings:", `plugin "needs-browser" requires capability "browser"`, "[capabilities]", ".spindle.toml"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("idle status output missing %q:\n%s", want, out.String())
		}
	}
}

func TestStatusEmptySpindleRepoPrintsHelpfulHint(t *testing.T) {
	cmd := Status(func() dispatch.Options {
		return dispatch.Options{Now: time.Now, Limits: dispatch.DefaultLimits()}
	})

	// 1. Spindle repo (.spindle.toml present) with 0 tasks -> prints helpful hint.
	spindleRepo := initNudgeRepo(t)
	writeTestFile(t, filepath.Join(spindleRepo, ".spindle.toml"), "merge = \"ask\"\n")
	t.Chdir(spindleRepo)

	var out, errs bytes.Buffer
	code := cmd.Run(context.Background(), nil, &out, &errs)
	if code != ok || errs.String() != "" {
		t.Fatalf("empty spindle status: code=%d stderr=%q", code, errs.String())
	}
	if !strings.HasPrefix(out.String(), "0 open tasks (Spindle is active via .spindle.toml).\n") ||
		!strings.Contains(out.String(), "spindle task add") ||
		!strings.Contains(out.String(), "spindle serve") ||
		strings.Contains(out.String(), "spindle new") {
		t.Fatalf("unexpected empty spindle status:\n%s", out.String())
	}

	// 2. Non-Spindle repo (no .spindle.toml) with 0 tasks stays silent.
	plainRepo := initNudgeRepo(t)
	t.Chdir(plainRepo)
	out.Reset()
	errs.Reset()
	code = cmd.Run(context.Background(), nil, &out, &errs)
	if code != ok || out.Len() != 0 || errs.Len() != 0 {
		t.Fatalf("plain repo status: code=%d out=%q err=%q, want silent exit 0", code, out.String(), errs.String())
	}
}

func TestTaskAddAllowSerialFlag(t *testing.T) {
	remote := t.TempDir()
	testutil.RunGit(t, remote, "init", "-q", "--bare", "-b", "main")

	repo := initNudgeRepo(t)
	testutil.RunGit(t, repo, "config", "user.name", "Test User")
	testutil.RunGit(t, repo, "config", "user.email", "test@example.com")
	testutil.RunGit(t, repo, "remote", "add", "origin", remote)
	writeTestFile(t, filepath.Join(repo, ".spindle.toml"), "max_tasks = 2\n")
	testutil.RunGit(t, repo, "add", ".spindle.toml")
	testutil.RunGit(t, repo, "commit", "-q", "-m", "add control")
	testutil.RunGit(t, repo, "push", "-q", "-u", "origin", "main")
	testutil.RunGit(t, repo, "remote", "set-head", "origin", "--auto")

	draftA := filepath.Join(t.TempDir(), "alpha")
	writeTestFile(t, filepath.Join(draftA, "task.toml"), "title = \"Alpha\"\ntouches = [\"a.txt\"]\n\n[[accept]]\nrule = \"works\"\nquestion = \"did it work?\"\ndeliverable = true\n")
	writeTestFile(t, filepath.Join(draftA, "spec.md"), "# Alpha\n\n## Decisions\n\n- Default.\n")

	draftB := filepath.Join(t.TempDir(), "beta")
	writeTestFile(t, filepath.Join(draftB, "task.toml"), "title = \"Beta\"\nneeds = [\"alpha\"]\ntouches = [\"b.txt\"]\n\n[[accept]]\nrule = \"works\"\nquestion = \"did it work?\"\ndeliverable = true\n")
	writeTestFile(t, filepath.Join(draftB, "spec.md"), "# Beta\n\n## Decisions\n\n- Default.\n")

	t.Chdir(repo)

	// Refused by default on both --check and normal add.
	for _, args := range [][]string{
		{"task", "add", "--check", draftA, draftB},
		{"task", "add", draftA, draftB},
	} {
		code, stdout, stderr := runHere(t, args...)
		if code != refused {
			t.Fatalf("args=%v: exit=%d, want %d; stdout=%q stderr=%q", args, code, refused, stdout, stderr)
		}
		if !strings.Contains(stderr, "parallel width = 1") || !strings.Contains(stderr, "--allow-serial") {
			t.Errorf("args=%v: stderr = %q", args, stderr)
		}
	}

	// Accepted with --allow-serial on --check and normal add.
	if code, stdout, stderr := runHere(t, "task", "add", "--check", "--allow-serial", draftA, draftB); code != ok {
		t.Fatalf("add --check --allow-serial: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr := runHere(t, "task", "add", "--allow-serial", draftA, draftB)
	if code != ok {
		t.Fatalf("add --allow-serial: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "on trunk since commit ") {
		t.Errorf("unexpected stdout: %q", stdout)
	}
}

func TestTaskAddAllowOpenFlag(t *testing.T) {
	remote := t.TempDir()
	testutil.RunGit(t, remote, "init", "-q", "--bare", "-b", "main")

	repo := initNudgeRepo(t)
	testutil.RunGit(t, repo, "remote", "add", "origin", remote)
	writeTestFile(t, filepath.Join(repo, ".spindle.toml"), "max_tasks = 2\n")
	testutil.RunGit(t, repo, "add", ".spindle.toml")
	testutil.RunGit(t, repo, "commit", "-q", "-m", "add control")
	testutil.RunGit(t, repo, "push", "-q", "-u", "origin", "main")
	testutil.RunGit(t, repo, "remote", "set-head", "origin", "--auto")

	draft := filepath.Join(t.TempDir(), "open-draft")
	writeTestFile(t, filepath.Join(draft, "task.toml"), "title = \"Open draft\"\ntouches = [\"a.txt\"]\n\n[[accept]]\nrule = \"works\"\nquestion = \"did it work?\"\ndeliverable = true\n")
	writeTestFile(t, filepath.Join(draft, "spec.md"), "# Open draft\n\nPort is TBD.\n")

	t.Chdir(repo)

	code, _, stderr := runHere(t, "task", "add", "--check", draft)
	if code != refused || !strings.Contains(stderr, "## Decisions") || !strings.Contains(stderr, "--allow-open") {
		t.Fatalf("without --allow-open: exit=%d stderr=%q", code, stderr)
	}

	code, stdout, stderr := runHere(t, "task", "add", "--check", "--allow-open", draft)
	if code != ok || !strings.Contains(stdout, "valid, and nothing was written") {
		t.Fatalf("with --allow-open: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestServeUntilDoneFlags(t *testing.T) {
	// --once and --until-done together must be rejected as misuse (exit 2).
	code, _, stderr := runHere(t, "serve", "--once", "--until-done")
	if code != refused || !strings.Contains(stderr, "--once and --until-done cannot be used together") {
		t.Fatalf("serve --once --until-done: exit=%d stderr=%q", code, stderr)
	}
}

func TestTaskPriorityCommand(t *testing.T) {
	// Usage errors outside a repo.
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"task", "priority"}, "needs <id> and <normal|high|urgent>"},
		{[]string{"task", "priority", "alpha"}, "needs <id> and <normal|high|urgent>"},
		{[]string{"task", "priority", "alpha", "high", "extra"}, "needs <id> and <normal|high|urgent>"},
		{[]string{"task", "priority", "alpha", "critical"}, `must be "normal", "high", or "urgent"`},
	} {
		code, _, stderr := runHere(t, tc.args...)
		if code != refused || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, "usage: spindle task priority") {
			t.Errorf("%v: exit=%d stderr=%q, want %q", tc.args, code, stderr, tc.want)
		}
	}

	// End-to-end CLI test against a real bare remote.
	remote := t.TempDir()
	testutil.RunGit(t, remote, "init", "-q", "--bare", "-b", "main")
	repo := initNudgeRepo(t)
	testutil.RunGit(t, repo, "config", "user.name", "Alice")
	testutil.RunGit(t, repo, "config", "user.email", "alice@example.com")
	testutil.RunGit(t, repo, "remote", "add", "origin", remote)
	writeTestFile(t, filepath.Join(repo, ".spindle.toml"), "max_tasks = 2\n")
	testutil.RunGit(t, repo, "add", ".spindle.toml")
	testutil.RunGit(t, repo, "commit", "-q", "-m", "init")
	testutil.RunGit(t, repo, "push", "-q", "-u", "origin", "main")
	testutil.RunGit(t, repo, "remote", "set-head", "origin", "--auto")

	draftA := filepath.Join(t.TempDir(), "alpha")
	writeTestFile(t, filepath.Join(draftA, "task.toml"), "title = \"Alpha\"\ntouches = [\"a.txt\"]\n\n[[accept]]\nrule = \"works\"\nquestion = \"did it work?\"\ndeliverable = true\n")
	writeTestFile(t, filepath.Join(draftA, "spec.md"), "# Alpha\n\n## Decisions\n\n- Keep it simple.\n")

	draftB := filepath.Join(t.TempDir(), "beta")
	writeTestFile(t, filepath.Join(draftB, "task.toml"), "title = \"Beta\"\ntouches = [\"b.txt\"]\n\n[[accept]]\nrule = \"works\"\nquestion = \"did it work?\"\ndeliverable = true\n")
	writeTestFile(t, filepath.Join(draftB, "spec.md"), "# Beta\n\n## Decisions\n\n- Keep it simple.\n")

	t.Chdir(repo)
	if code, _, stderr := runHere(t, "task", "add", draftA, draftB); code != ok {
		t.Fatalf("task add: exit=%d stderr=%q", code, stderr)
	}

	// Promote alpha to high.
	code, stdout, stderr := runHere(t, "task", "priority", "alpha", "high")
	if code != ok || !strings.Contains(stdout, "set priority of alpha to high (commit ") {
		t.Fatalf("priority alpha high: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Idempotent second call reports already set.
	code, stdout, stderr = runHere(t, "task", "priority", "alpha", "high")
	if code != ok || !strings.Contains(stdout, "alpha already has priority high") {
		t.Fatalf("priority alpha high (repeat): exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Promoting beta to high by same author is refused (1-per-author cap).
	code, _, stderr = runHere(t, "task", "priority", "beta", "high")
	if code != refused || !strings.Contains(stderr, "alpha") || !strings.Contains(stderr, `spindle task priority alpha normal`) {
		t.Fatalf("priority beta high should be refused: exit=%d stderr=%q", code, stderr)
	}

	// Demote alpha to normal, then promote beta to high.
	code, stdout, stderr = runHere(t, "task", "priority", "alpha", "normal")
	if code != ok || !strings.Contains(stdout, "set priority of alpha to normal (commit ") {
		t.Fatalf("priority alpha normal: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	alphaTOML := testutil.RunGit(t, repo, "show", "origin/main:docs/spindle/tasks/alpha/task.toml")
	if strings.Contains(alphaTOML, "priority") {
		t.Errorf("expected priority line removed from alpha/task.toml, got:\n%s", alphaTOML)
	}

	code, stdout, stderr = runHere(t, "task", "priority", "beta", "high")
	if code != ok || !strings.Contains(stdout, "set priority of beta to high (commit ") {
		t.Fatalf("priority beta high after demote: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// Unknown task is refused cleanly.
	code, _, stderr = runHere(t, "task", "priority", "no-such-task", "high")
	if code != refused || !strings.Contains(stderr, `there is no task "no-such-task"`) {
		t.Fatalf("priority missing task: exit=%d stderr=%q", code, stderr)
	}
}
