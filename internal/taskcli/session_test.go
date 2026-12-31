package taskcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/testutil"
)

func initSpindleTestRepo(t *testing.T, withControl bool) string {
	t.Helper()
	dir := t.TempDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	testutil.RunGit(t, dir, "init", "-q", "-b", "main")
	if withControl {
		if err := os.WriteFile(filepath.Join(dir, ".spindle.toml"), []byte("merge = \"ask\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, dir, "add", ".spindle.toml")
	} else {
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, dir, "add", "README.md")
	}
	testutil.RunGit(t, dir, "-c", "user.name=Test", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")
	return dir
}

func TestRecordSessionMarkerRefreshAndPrune(t *testing.T) {
	mainRoot := t.TempDir()
	t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	// 1. Writes expected sha256(agent + ":" + sessionId) file.
	if err := RecordSessionMarker(mainRoot, "agy", "conv-123", "session-start", t0); err != nil {
		t.Fatal(err)
	}
	wantSum := fmt.Sprintf("%x", sha256.Sum256([]byte("agy:conv-123")))
	markerPath := filepath.Join(mainRoot, ".spindle", "sessions", wantSum)
	fi, err := os.Stat(markerPath)
	if err != nil {
		t.Fatalf("marker missing at %s: %v", markerPath, err)
	}
	if !fi.ModTime().Equal(t0) {
		t.Fatalf("mtime = %v, want %v", fi.ModTime(), t0)
	}

	// 2. Within 1h -> does NOT refresh mtime.
	t30m := t0.Add(30 * time.Minute)
	if err := RecordSessionMarker(mainRoot, "agy", "conv-123", "pre-tool-use", t30m); err != nil {
		t.Fatal(err)
	}
	fi2, _ := os.Stat(markerPath)
	if !fi2.ModTime().Equal(t0) {
		t.Fatalf("mtime changed within 1h: got %v, want %v", fi2.ModTime(), t0)
	}

	// 3. Past 1h -> refreshes mtime.
	t65m := t0.Add(65 * time.Minute)
	if err := RecordSessionMarker(mainRoot, "agy", "conv-123", "pre-tool-use", t65m); err != nil {
		t.Fatal(err)
	}
	fi3, _ := os.Stat(markerPath)
	if !fi3.ModTime().Equal(t65m) {
		t.Fatalf("mtime not refreshed after 1h: got %v, want %v", fi3.ModTime(), t65m)
	}

	// 4. Pruning past 200 entries keeps the 150 newest.
	pruneRoot := t.TempDir()
	base := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 205; i++ {
		id := fmt.Sprintf("sess-%03d", i)
		if err := RecordSessionMarker(pruneRoot, "claude", id, "session-start", base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(pruneRoot, ".spindle", "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 155 || len(entries) < 150 {
		t.Fatalf("pruned entry count = %d, want around 150..154", len(entries))
	}
	// Oldest entry (sess-000) must have been pruned, newest (sess-204) must remain.
	if HasSessionMarker(pruneRoot, "claude", "sess-000") {
		t.Fatalf("oldest marker sess-000 was not pruned")
	}
	if !HasSessionMarker(pruneRoot, "claude", "sess-204") {
		t.Fatalf("newest marker sess-204 was pruned unexpectedly")
	}
}

func TestHooksRecordSessionMarkersInSpindleRepos(t *testing.T) {
	spindleRepo := initSpindleTestRepo(t, true)
	nonSpindleRepo := initSpindleTestRepo(t, false)

	runHook := func(args []string, payload string) int {
		var out, errb bytes.Buffer
		c := &call{
			ctx:     context.Background(),
			options: dispatch.Options{Now: time.Now},
			args:    args,
			stdin:   strings.NewReader(payload),
			stdout:  &out,
			stderr:  &errb,
		}
		return c.hook()
	}

	// 1. agy session-start records both conversationId and rootConversationId.
	agyPayload := fmt.Sprintf(`{"hookEventName":"SessionStart","conversationId":"agy-child","rootConversationId":"agy-root","cwd":%q}`, spindleRepo)
	if code := runHook([]string{"--format", "agy", "session-start"}, agyPayload); code != 0 {
		t.Fatalf("agy session-start exit=%d", code)
	}
	if !HasSessionMarker(spindleRepo, "agy", "agy-child") || !HasSessionMarker(spindleRepo, "agy", "agy-root") {
		t.Fatalf("expected agy markers for both conversationId and rootConversationId")
	}

	// 2. claude pre-tool-use records session_id.
	claudePayload := fmt.Sprintf(`{"session_id":"cl-pre-1","cwd":%q,"tool_input":{"command":"echo hi"}}`, spindleRepo)
	if code := runHook([]string{"pre-tool-use"}, claudePayload); code != 0 {
		t.Fatalf("claude pre-tool-use exit=%d", code)
	}
	if !HasSessionMarker(spindleRepo, "claude", "cl-pre-1") {
		t.Fatalf("expected claude pre-tool-use marker")
	}

	// 3. codex post-tool-use records session_id + CODEX_THREAD_ID env.
	t.Setenv("CODEX_THREAD_ID", "codex-env-thread")
	codexPayload := fmt.Sprintf(`{"session_id":"codex-post-1","cwd":%q,"tool_name":"Bash"}`, spindleRepo)
	if code := runHook([]string{"--format", "codex", "post-tool-use"}, codexPayload); code != 0 {
		t.Fatalf("codex post-tool-use exit=%d", code)
	}
	if !HasSessionMarker(spindleRepo, "codex", "codex-post-1") || !HasSessionMarker(spindleRepo, "codex", "codex-env-thread") {
		t.Fatalf("expected codex post-tool-use markers for payload and env")
	}

	// 4. Non-Spindle repo records NOTHING.
	nonPayload := fmt.Sprintf(`{"session_id":"ignored-sess","cwd":%q}`, nonSpindleRepo)
	if code := runHook([]string{"session-start"}, nonPayload); code != 0 {
		t.Fatalf("non-spindle session-start exit=%d", code)
	}
	if HasSessionMarker(nonSpindleRepo, "claude", "ignored-sess") {
		t.Fatalf("marker should not be recorded in non-Spindle repo")
	}
}

func TestSessionCheckExitCodesAndClipboard(t *testing.T) {
	spindleRepo := initSpindleTestRepo(t, true)
	nonSpindleRepo := initSpindleTestRepo(t, false)
	notGitDir := t.TempDir()

	mapEnv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	// 1. Outside git repo -> exit 0.
	var out, errb bytes.Buffer
	code := RunSessionCheck(context.Background(), nil, SessionCheckEnv{
		Dir:    notGitDir,
		Getenv: mapEnv(map[string]string{"CLAUDE_SESSION_ID": "s1"}),
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("outside git: code=%d want 0", code)
	}

	// 2. Non-Spindle repo -> exit 0.
	code = RunSessionCheck(context.Background(), nil, SessionCheckEnv{
		Dir:    nonSpindleRepo,
		Getenv: mapEnv(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "c1"}),
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("non-spindle repo: code=%d want 0", code)
	}

	// 3. In CI -> exit 0.
	for _, ciKey := range []string{"CI", "GITHUB_ACTIONS"} {
		code = RunSessionCheck(context.Background(), nil, SessionCheckEnv{
			Dir:    spindleRepo,
			Getenv: mapEnv(map[string]string{ciKey: "true", "CODEX_THREAD_ID": "t1"}),
		}, &out, &errb)
		if code != 0 {
			t.Fatalf("in CI (%s): code=%d want 0", ciKey, code)
		}
	}

	// 4. Human terminal (no agent env vars) -> exit 0.
	code = RunSessionCheck(context.Background(), nil, SessionCheckEnv{
		Dir:    spindleRepo,
		Getenv: mapEnv(map[string]string{}),
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("human terminal: code=%d want 0", code)
	}

	// 5. Missing marker -> exit 1 with exact restart one-liner for each harness.
	for _, tc := range []struct {
		envKey  string
		cliName string
	}{
		{"ANTIGRAVITY_CONVERSATION_ID", "agy"},
		{"CODEX_THREAD_ID", "codex"},
		{"CLAUDE_SESSION_ID", "claude"},
	} {
		out.Reset()
		errb.Reset()
		code = RunSessionCheck(context.Background(), nil, SessionCheckEnv{
			Dir:    spindleRepo,
			Getenv: mapEnv(map[string]string{tc.envKey: "unmarked-id"}),
		}, &out, &errb)
		wantLine := fmt.Sprintf("cd '%s' && git pull --ff-only origin main && %s\n", spindleRepo, tc.cliName)
		if code != 1 || out.String() != wantLine {
			t.Fatalf("%s unmarked: code=%d out=%q want=%q", tc.cliName, code, out.String(), wantLine)
		}
	}

	// 6. --copy succeeds -> copies exact one-liner and prints (copied to clipboard).
	out.Reset()
	errb.Reset()
	var copiedText string
	code = RunSessionCheck(context.Background(), []string{"--copy"}, SessionCheckEnv{
		Dir:    spindleRepo,
		Getenv: mapEnv(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "unmarked-copy"}),
		CopyClipboard: func(_ context.Context, text string) error {
			copiedText = text
			return nil
		},
	}, &out, &errb)
	wantCmd := fmt.Sprintf("cd '%s' && git pull --ff-only origin main && agy", spindleRepo)
	if code != 1 || copiedText != wantCmd || out.String() != wantCmd+" (copied to clipboard)\n" {
		t.Fatalf("--copy success: code=%d copied=%q out=%q", code, copiedText, out.String())
	}

	// 7. --copy fails best-effort -> still prints one-liner without (copied to clipboard).
	out.Reset()
	code = RunSessionCheck(context.Background(), []string{"--copy"}, SessionCheckEnv{
		Dir:    spindleRepo,
		Getenv: mapEnv(map[string]string{"CODEX_THREAD_ID": "unmarked-copy-fail"}),
		CopyClipboard: func(_ context.Context, _ string) error {
			return errors.New("no display")
		},
	}, &out, &errb)
	wantCodex := fmt.Sprintf("cd '%s' && git pull --ff-only origin main && codex\n", spindleRepo)
	if code != 1 || out.String() != wantCodex {
		t.Fatalf("--copy fail: code=%d out=%q want=%q", code, out.String(), wantCodex)
	}

	// 8. Recorded marker -> exit 0!
	if err := RecordSessionMarker(spindleRepo, "agy", "marked-conv", "session-start", time.Now()); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code = RunSessionCheck(context.Background(), nil, SessionCheckEnv{
		Dir:    spindleRepo,
		Getenv: mapEnv(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "marked-conv"}),
	}, &out, &errb)
	if code != 0 || out.Len() != 0 {
		t.Fatalf("marked session: code=%d out=%q want 0/empty", code, out.String())
	}

	// 9. CLAUDE_CODE_SESSION_ID detection (unmarked -> exit 1 with claude CLI; marked -> exit 0).
	out.Reset()
	code = RunSessionCheck(context.Background(), nil, SessionCheckEnv{
		Dir:    spindleRepo,
		Getenv: mapEnv(map[string]string{"CLAUDE_CODE_SESSION_ID": "cc-sess-1"}),
	}, &out, &errb)
	wantCC := fmt.Sprintf("cd '%s' && git pull --ff-only origin main && claude\n", spindleRepo)
	if code != 1 || out.String() != wantCC {
		t.Fatalf("CLAUDE_CODE_SESSION_ID unmarked: code=%d out=%q want=%q", code, out.String(), wantCC)
	}
	if err := RecordSessionMarker(spindleRepo, "claude", "cc-sess-1", "session-start", time.Now()); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	code = RunSessionCheck(context.Background(), nil, SessionCheckEnv{
		Dir:    spindleRepo,
		Getenv: mapEnv(map[string]string{"CLAUDE_CODE_SESSION_ID": "cc-sess-1"}),
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("CLAUDE_CODE_SESSION_ID marked: code=%d want 0", code)
	}
}

func TestSessionCheckLinkedWorktreeAndCommandDispatch(t *testing.T) {
	mainRepo := initSpindleTestRepo(t, true)
	wtParent := t.TempDir()
	if real, err := filepath.EvalSymlinks(wtParent); err == nil {
		wtParent = real
	}
	wtDir := filepath.Join(wtParent, "linked-wt")
	testutil.RunGit(t, mainRepo, "worktree", "add", "-q", "-b", "feat-wt", wtDir)

	mapEnv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	// 1. Unmarked session inside linked worktree points restart command to mainRepo.
	var out, errb bytes.Buffer
	code := RunSessionCheck(context.Background(), nil, SessionCheckEnv{
		Dir:    wtDir,
		Getenv: mapEnv(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "wt-conv"}),
	}, &out, &errb)
	want := fmt.Sprintf("cd '%s' && git pull --ff-only origin main && agy\n", mainRepo)
	if code != 1 || out.String() != want {
		t.Fatalf("linked worktree unmarked: code=%d out=%q want=%q", code, out.String(), want)
	}

	// 2. Hook invoked inside linked worktree records marker under mainRepo/.spindle/sessions/.
	var hOut, hErr bytes.Buffer
	c := &call{
		ctx:     context.Background(),
		options: dispatch.Options{Now: time.Now},
		args:    []string{"--format", "agy", "post-tool-use"},
		stdin:   strings.NewReader(fmt.Sprintf(`{"conversationId":"wt-conv","cwd":%q,"toolCall":{"name":"read_file"}}`, wtDir)),
		stdout:  &hOut,
		stderr:  &hErr,
	}
	if hCode := c.hook(); hCode != 0 {
		t.Fatalf("worktree post-tool-use exit=%d stderr=%q", hCode, hErr.String())
	}
	if !HasSessionMarker(mainRepo, "agy", "wt-conv") {
		t.Fatalf("expected marker under mainRepo %s", mainRepo)
	}

	// 3. session check inside linked worktree now exits 0.
	out.Reset()
	code = RunSessionCheck(context.Background(), nil, SessionCheckEnv{
		Dir:    wtDir,
		Getenv: mapEnv(map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "wt-conv"}),
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("linked worktree marked: code=%d want 0", code)
	}

	// 4. formatRestartCommand quotes spaces and single quotes safely.
	gotCmd := formatRestartCommand("/tmp/my repo/o'brien", "codex")
	wantCmd := `cd '/tmp/my repo/o'\''brien' && git pull --ff-only origin main && codex`
	if gotCmd != wantCmd {
		t.Fatalf("formatRestartCommand = %q, want %q", gotCmd, wantCmd)
	}

	// 5. RunSessionCommand dispatch, help, and error exit codes.
	for _, tc := range []struct {
		name     string
		args     []string
		wantCode int
	}{
		{"no args", nil, refused},
		{"help", []string{"--help"}, ok},
		{"check help", []string{"check", "-h"}, ok},
		{"unknown subcommand", []string{"bogus"}, refused},
		{"unknown flag", []string{"check", "--nope"}, refused},
		{"extra positional", []string{"check", "extra"}, refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			errb.Reset()
			got := RunSessionCommand(context.Background(), tc.args, SessionCheckEnv{Dir: mainRepo, Getenv: mapEnv(nil)}, &out, &errb)
			if got != tc.wantCode {
				t.Fatalf("RunSessionCommand(%v) = %d, want %d (stdout=%q stderr=%q)", tc.args, got, tc.wantCode, out.String(), errb.String())
			}
		})
	}
}
