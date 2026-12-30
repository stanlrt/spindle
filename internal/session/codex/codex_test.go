//go:build unix

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/sessiontest"
	"github.com/stanlrt/spindle/internal/testutil"
)

const (
	testProgramEnv   = "SPINDLE_CODEX_TEST_PROGRAM"
	testSuperviseEnv = "SPINDLE_CODEX_TEST_SUPERVISE"
)

func TestMain(m *testing.M) {
	// Never let detached supervisors or stand-in codex processes inherit extra
	// file descriptors (such as an outer flock lock fd around `go test`).
	jobs.MarkCloseOnExec()

	if filepath.Base(os.Args[0]) == "codex" {
		os.Exit(standIn(os.Args[1:]))
	}
	if os.Getenv(testSuperviseEnv) == "1" {
		os.Unsetenv(testSuperviseEnv)
		n := len(os.Args)
		if n < 3 {
			fmt.Fprintln(os.Stderr, "codex test supervisor: want <jobs-dir> <id>")
			os.Exit(2)
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		code := (&jobs.Options{}).Supervise(ctx, os.Args[n-2], os.Args[n-1])
		stop()
		os.Exit(code)
	}
	os.Exit(sessiontest.Main(m.Run, func() session.Harness {
		if p := os.Getenv(testProgramEnv); p != "" {
			return testHarness(p)
		}
		return liveTestHarness()
	}))
}

func testSupervisorCmd(jDir, id string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "-test.run=^$", "--", jDir, id)
	cmd.Env = append(os.Environ(), testSuperviseEnv+"=1")
	return cmd, nil
}

func liveTestHarness() *harness {
	h := newHarness("codex")
	h.supervisor = testSupervisorCmd
	return h
}

func testHarness(program string) *harness {
	h := newHarness(program)
	h.limit = 10 * time.Second
	h.startTimeout = 10 * time.Second
	h.stopTimeout = 10 * time.Second
	h.poll = 15 * time.Millisecond
	h.supervisor = testSupervisorCmd
	return h
}

type scene struct {
	t         *testing.T
	root      string // main git checkout
	dir       string // linked worktree (Launch.Dir)
	brokenDir string // linked worktree with failing bwrap sandbox
	program   string
	stateFile string
	harness   *harness
}

func newScene(t *testing.T) *scene {
	t.Helper()
	base := resolve(t.TempDir())
	binDir := filepath.Join(base, "bin")
	if err := os.Mkdir(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(binDir, "codex")
	if err := os.Symlink(exe, program); err != nil {
		t.Fatal(err)
	}
	root, work := initRepoWithWorktree(t, filepath.Join(base, "repo"))
	_, broken := initRepoWithWorktree(t, filepath.Join(base, "broken-repo"))

	stateFile := filepath.Join(base, "standin-state.json")
	t.Setenv(standInStateFileEnv, stateFile)
	t.Setenv(standInBrokenDirEnv, broken)
	t.Setenv("CODEX_HOME", filepath.Join(base, "codex-home"))

	return &scene{
		t:         t,
		root:      root,
		dir:       work,
		brokenDir: broken,
		program:   program,
		stateFile: stateFile,
		harness:   testHarness(program),
	}
}

func initRepoWithWorktree(t *testing.T, base string) (root, linked string) {
	t.Helper()
	root, linked = filepath.Join(base, "main"), filepath.Join(base, "linked")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, root, "init", "-q")
	testutil.RunGit(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "first")
	testutil.RunGit(t, root, "worktree", "add", "-q", "-b", "task", linked)
	return root, linked
}

func (s *scene) stateDir(t *testing.T) string {
	t.Helper()
	d, ok, err := stateDirFor(context.Background(), resolve(s.dir))
	if err != nil || !ok {
		t.Fatalf("stateDirFor(%s) = %q, %v, %v", s.dir, d, ok, err)
	}
	return d
}

const (
	sampleThreadID         = "01a2bc91-e250-7512-9e9c-dc1a1c9deab7"
	codexStartPayload      = `{"session_id":"` + sampleThreadID + `","transcript_path":"/tmp/rollout.jsonl","cwd":"/w","hook_event_name":"SessionStart","source":"startup"}`
	codexResumePayload     = `{"session_id":"` + sampleThreadID + `","transcript_path":"/tmp/rollout.jsonl","cwd":"/w","hook_event_name":"SessionStart","source":"resume"}`
	codexStopPayload       = `{"session_id":"` + sampleThreadID + `","turn_id":"turn_1","transcript_path":"/tmp/rollout.jsonl","cwd":"/w","hook_event_name":"Stop","model":"gpt-6-luna","permission_mode":"bypassPermissions","stop_hook_active":false,"last_assistant_message":"done"}`
	codexPreToolUsePayload = `{"session_id":"` + sampleThreadID + `","cwd":"/w","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"echo hi"}}`
)

func TestContract(t *testing.T) {
	sessiontest.Run(t, func(t *testing.T) sessiontest.Subject {
		s := newScene(t)
		return sessiontest.Subject{
			Harness: s.harness,
			Launch:  session.Launch{Name: "contract", Dir: s.dir, Model: "gpt-6-luna", Permission: "workspace-write"},
			Works:   "work",
			Answers: "answer",
			WritesEnv: func(file string) string {
				return "env " + file
			},
			// codex exec runs with approval_policy="never" (no interactive prompts)
			// and has no daemon tracking terminal sessions.
			Asks:           "",
			OpenInTerminal: nil,
			ListDelay:      200 * time.Millisecond,
			Untrusted:      s.brokenDir,
			CallerEnv: []string{
				testProgramEnv + "=" + s.program,
				standInStateFileEnv + "=" + s.stateFile,
				standInBrokenDirEnv + "=" + s.brokenDir,
			},
			Timeout: 15 * time.Second,
			Hooks: []sessiontest.Hook{
				{
					Event:   session.HookStart,
					Payload: codexStartPayload,
					Want:    session.HookInput{SessionID: sampleThreadID, Source: "startup", Dir: "/w"},
				},
				{
					Event:   session.HookStart,
					Payload: codexResumePayload,
					Want:    session.HookInput{SessionID: sampleThreadID, Source: "resume", Dir: "/w"},
				},
				{
					Event:   session.HookStop,
					Payload: codexStopPayload,
					Want:    session.HookInput{SessionID: sampleThreadID, Dir: "/w"},
				},
			},
		}
	})
}

func TestParseStream(t *testing.T) {
	bigText := strings.Repeat("a", 128*1024) // exceeds bufio.Scanner's 64 KiB limit
	cases := []struct {
		name      string
		input     string
		complete  bool
		wantID    string
		wantDone  bool
		wantFail  bool
		wantMsg   string
		wantBad   bool
		wantDiags int
	}{
		{
			name: "clean turn with warning item, bracket stderr lines, and long line",
			input: "[2026-12-30T03:00:00Z WARN codex_core] tracing line\n" +
				`{"type":"thread.started","thread_id":"t-1"}` + "\n" +
				"WARNING: non-json stderr line\n" +
				"[WARN] hook stderr line\n" +
				"spindle: systemd scope unavailable\n" +
				`{"type":"turn.started"}` + "\n" +
				`{"type":"item.completed","item":{"type":"error","message":"hook trust notice"}}` + "\n" +
				`{"type":"future.event","error":[1,2,3],"message":{"nested":true}}` + "\n" +
				`{"type":"item.completed","item":{"type":"agent_message","phase":"final_answer","text":"` + bigText + `"}}` + "\n" +
				`{"type":"turn.completed","usage":{"input_tokens":1}}` + "\n",
			complete:  true,
			wantID:    "t-1",
			wantDone:  true,
			wantDiags: 4,
		},
		{
			name: "turn failed with top-level error",
			input: `{"type":"thread.started","thread_id":"t-2"}` + "\n" +
				`{"type":"error","message":"unknown model"}` + "\n" +
				`{"type":"turn.failed","error":{"message":"unknown model"}}` + "\n",
			complete: true,
			wantID:   "t-2",
			wantFail: true,
			wantMsg:  "unknown model",
		},
		{
			name:     "partial trailing json ignored while live",
			input:    `{"type":"thread.started","thread_id":"t-3"}` + "\n" + `{"type":"item.compl`,
			complete: false,
			wantID:   "t-3",
		},
		{
			name:     "partial trailing json is corrupt when complete",
			input:    `{"type":"thread.started","thread_id":"t-3"}` + "\n" + `{"type":"item.compl`,
			complete: true,
			wantID:   "t-3",
			wantBad:  true,
		},
		{
			name:     "object missing type is corrupt",
			input:    `{"foo":"bar"}` + "\n",
			complete: true,
			wantBad:  true,
		},
		{
			name:     "non-string type is corrupt",
			input:    `{"type":123}` + "\n",
			complete: true,
			wantBad:  true,
		},
		{
			name:     "thread.started missing thread_id is corrupt",
			input:    `{"type":"thread.started"}` + "\n",
			complete: true,
			wantBad:  true,
		},
		{
			name:     "trailing tokens after json object is corrupt",
			input:    `{"type":"turn.completed"} junk` + "\n",
			complete: true,
			wantDone: false,
			wantBad:  true,
		},
		{
			name:     "valid json array is corrupt",
			input:    `["not","an","object"]` + "\n",
			complete: true,
			wantBad:  true,
		},
		{
			name:     "json null is corrupt",
			input:    "null\n",
			complete: true,
			wantBad:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseStream(strings.NewReader(tc.input), tc.complete)
			if err != nil {
				t.Fatalf("parseStream returned read error: %v", err)
			}
			if got.threadID != tc.wantID {
				t.Errorf("threadID = %q, want %q", got.threadID, tc.wantID)
			}
			if got.hasTurnCompleted != tc.wantDone {
				t.Errorf("hasTurnCompleted = %v, want %v", got.hasTurnCompleted, tc.wantDone)
			}
			if got.hasTurnFailed != tc.wantFail {
				t.Errorf("hasTurnFailed = %v, want %v", got.hasTurnFailed, tc.wantFail)
			}
			if got.turnFailMsg != tc.wantMsg {
				t.Errorf("turnFailMsg = %q, want %q", got.turnFailMsg, tc.wantMsg)
			}
			if (got.corruptErr != nil) != tc.wantBad {
				t.Errorf("corruptErr = %v, wantBad = %v", got.corruptErr, tc.wantBad)
			}
			if tc.wantDiags > 0 && len(got.diagnostics) != tc.wantDiags {
				t.Errorf("len(diagnostics) = %d, want %d (%v)", len(got.diagnostics), tc.wantDiags, got.diagnostics)
			}
		})
	}
}

func TestObserveStreamSemantics(t *testing.T) {
	now := time.Now()
	intPtr := func(v int) *int { return &v }

	writeLog := func(t *testing.T, content string) (jDir, logPath string) {
		t.Helper()
		jDir = t.TempDir()
		logPath = filepath.Join(jDir, "j1.log")
		if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return jDir, logPath
	}

	t.Run("exit 0 with turn.completed is clean Ended", func(t *testing.T) {
		jDir, log := writeLog(t, `{"type":"thread.started","thread_id":"t1"}`+"\n"+`{"type":"turn.completed"}`+"\n")
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: log})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || obs.Detail != "completed" {
			t.Errorf("got %+v, want Ended/completed", obs)
		}
	})

	t.Run("exit 0 with corrupt JSON returns error (never clean end)", func(t *testing.T) {
		jDir, log := writeLog(t, `{"type":"thread.started","thread_id":"t1"}`+"\n{broken\n"+`{"type":"turn.completed"}`+"\n")
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: log}); err == nil {
			t.Errorf("expected error for corrupt JSON on exit 0, got %+v", obs)
		}
	})

	t.Run("exit 0 without turn.completed returns error (never clean end)", func(t *testing.T) {
		jDir, log := writeLog(t, `{"type":"thread.started","thread_id":"t1"}`+"\n"+`{"type":"turn.started"}`+"\n")
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: log}); err == nil {
			t.Errorf("expected error for missing turn.completed on exit 0, got %+v", obs)
		}
	})

	t.Run("exit 0 with unknown JSON schema returns error", func(t *testing.T) {
		jDir, log := writeLog(t, `{"event":"done"}`+"\n")
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: log}); err == nil {
			t.Errorf("expected error for unknown JSON schema on exit 0, got %+v", obs)
		}
	})

	t.Run("exit 1 with turn.failed reports turn failed", func(t *testing.T) {
		jDir, log := writeLog(t, `{"type":"thread.started","thread_id":"t1"}`+"\n"+`{"type":"turn.failed","error":{"message":"bad model"}}`+"\n")
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(1), Log: log})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || obs.Detail != "turn failed: bad model" {
			t.Errorf("got %+v, want Ended / turn failed: bad model", obs)
		}
	})

	t.Run("SIGKILL mid-JSON line reports Ended without turn.completed", func(t *testing.T) {
		jDir, log := writeLog(t, `{"type":"thread.started","thread_id":"t1"}`+"\n"+`{"type":"item.comp`)
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(137), Log: log})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || !strings.Contains(obs.Detail, "137") || strings.Contains(obs.Detail, "completed\"") {
			t.Errorf("got %+v, want Ended with exit 137 detail", obs)
		}
	})

	t.Run("stopped job reports Ended stopped", func(t *testing.T) {
		jDir := t.TempDir()
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(143), Stopped: true, Log: filepath.Join(jDir, "j1.log")})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || obs.Detail != "stopped" {
			t.Errorf("got %+v, want Ended/stopped", obs)
		}
	})

	t.Run("lost job without Ended reports Ended lost", func(t *testing.T) {
		jDir := t.TempDir()
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", SupervisorPID: 9999999, SupervisorStart: "dead"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || obs.Detail != "lost" {
			t.Errorf("got %+v, want Ended/lost", obs)
		}
	})

	t.Run("unreadable log returns error", func(t *testing.T) {
		jDir := t.TempDir()
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: filepath.Join(jDir, "j1.log")}); err == nil {
			t.Errorf("expected error for missing log, got %+v", obs)
		}
	})

	t.Run("tampered job.Log escaping jobsDir is rejected", func(t *testing.T) {
		jDir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "j1.log")
		if err := os.WriteFile(outside, []byte(`{"type":"turn.completed"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: outside}); err == nil {
			t.Errorf("expected error for tampered job.Log escaping jDir, got %+v", obs)
		}
	})
}

func TestObserveViaStandInEndStates(t *testing.T) {
	ctx := context.Background()

	t.Run("warning item and stderr notice still complete cleanly", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "warning-item"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForState(t, s.harness, r, session.Ended)
		got, err := s.harness.Observe(ctx, []session.Ref{r})
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		if got[r].Detail != "completed" {
			t.Errorf("detail = %q, want completed", got[r].Detail)
		}
	})

	t.Run("stderr lines starting with bracket before and after thread.started succeed", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "stderr-bracket"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForState(t, s.harness, r, session.Ended)
		got, err := s.harness.Observe(ctx, []session.Ref{r})
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		if got[r].Detail != "completed" {
			t.Errorf("detail = %q, want completed", got[r].Detail)
		}
	})

	t.Run("turn.failed reported with message", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "turn-failed"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForState(t, s.harness, r, session.Ended)
		got, err := s.harness.Observe(ctx, []session.Ref{r})
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		if !strings.Contains(got[r].Detail, "model not found") {
			t.Errorf("detail = %q, want message 'model not found'", got[r].Detail)
		}
	})

	t.Run("corrupt JSON on exit 0 makes Observe return an error", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "corrupt-exit-0"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForObserveError(t, s.harness, r)
	})

	t.Run("missing turn.completed on exit 0 makes Observe return an error", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "no-turn-completed-exit-0"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForObserveError(t, s.harness, r)
	})
}

func TestPreflight(t *testing.T) {
	ctx := context.Background()

	t.Run("good version and working sandbox", func(t *testing.T) {
		s := newScene(t)
		if err := s.harness.Preflight(ctx, s.dir); err != nil {
			t.Errorf("Preflight: %v", err)
		}
	})

	t.Run("broken bwrap sandbox returns SetupError with actionable fix", func(t *testing.T) {
		s := newScene(t)
		err := s.harness.Preflight(ctx, s.brokenDir)
		var setup *session.SetupError
		if !errors.As(err, &setup) {
			t.Fatalf("Preflight returned %v, want *session.SetupError", err)
		}
		if !strings.Contains(setup.Reason, "RTM_NEWADDR") {
			t.Errorf("Reason = %q, want bwrap error text", setup.Reason)
		}
		if !strings.Contains(setup.Fix, "bwrap") || !strings.Contains(setup.Fix, "codex sandbox") {
			t.Errorf("Fix = %q, want actionable bwrap and verify command", setup.Fix)
		}
	})

	t.Run("old version returns SetupError", func(t *testing.T) {
		s := newScene(t)
		t.Setenv(standInVersionEnv, "0.100.0")
		err := s.harness.Preflight(ctx, s.dir)
		var setup *session.SetupError
		if !errors.As(err, &setup) {
			t.Fatalf("Preflight returned %v, want *session.SetupError", err)
		}
		if !strings.Contains(setup.Reason, "0.100.0") || setup.Fix == "" {
			t.Errorf("unexpected SetupError: %#v", setup)
		}
	})

	t.Run("missing binary returns SetupError", func(t *testing.T) {
		for _, prog := range []string{"no-such-codex-binary-in-path", filepath.Join(t.TempDir(), "no-such-codex")} {
			h := testHarness(prog)
			err := h.Preflight(ctx, t.TempDir())
			var setup *session.SetupError
			if !errors.As(err, &setup) {
				t.Fatalf("Preflight(%q) returned %v, want *session.SetupError", prog, err)
			}
		}
	})

	t.Run("unparseable version returns ordinary error", func(t *testing.T) {
		s := newScene(t)
		t.Setenv(standInRawVersionEnv, "codex-cli unknown")
		err := s.harness.Preflight(ctx, s.dir)
		if err == nil {
			t.Fatal("expected error for unparseable version")
		}
		var setup *session.SetupError
		if errors.As(err, &setup) {
			t.Errorf("expected ordinary error, got SetupError: %v", setup)
		}
	})

	t.Run("sandbox timeout is ordinary error, not SetupError", func(t *testing.T) {
		s := newScene(t)
		s.harness.limit = 100 * time.Millisecond
		t.Setenv(standInSandboxSleepEnv, "2s")
		err := s.harness.Preflight(ctx, s.dir)
		if err == nil {
			t.Fatal("expected timeout error")
		}
		var setup *session.SetupError
		if errors.As(err, &setup) {
			t.Errorf("timeout must not be SetupError, got: %v", setup)
		}
	})

	t.Run("cancelled context returns context.Canceled", func(t *testing.T) {
		s := newScene(t)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		err := s.harness.Preflight(cctx, s.dir)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Preflight returned %v, want context.Canceled", err)
		}
	})
}

func TestLaunchArgsEnvAndValidation(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	for _, name := range nestedEnv {
		t.Setenv(name, "outer-value")
	}
	t.Setenv("OPENAI_API_KEY", "sk-user-key")

	sandboxEnvFile := filepath.Join(t.TempDir(), "sandbox-env.txt")
	t.Setenv(standInSandboxEnvFileEnv, sandboxEnvFile)

	envFile := filepath.Join(t.TempDir(), "env.txt")
	l := session.Launch{
		Name:       "task-1",
		Dir:        s.dir,
		Model:      "gpt-6-luna",
		Permission: "read-only",
		Prompt:     "env " + envFile,
		Env:        map[string]string{"MY_VAR": "from-launch", "CLAUDECODE": "explicit-override"},
	}
	r, err := s.harness.Start(ctx, l)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
	waitForState(t, s.harness, r, session.Ended)

	// Verify Launch.Env reached sandboxCheck too.
	sbData, err := os.ReadFile(sandboxEnvFile)
	if err != nil {
		t.Fatalf("read sandbox env file: %v", err)
	}
	if !strings.Contains(string(sbData), "MY_VAR=from-launch\n") {
		t.Errorf("sandboxCheck did not receive Launch.Env MY_VAR")
	}

	// Verify exact CLI invocations (sandbox check + exec).
	st, err := readStandInState(s.stateFile)
	if err != nil {
		t.Fatalf("readStandInState: %v", err)
	}
	if len(st.Calls) != 2 {
		t.Fatalf("got %d calls %v, want 2 (sandbox + exec)", len(st.Calls), st.Calls)
	}
	wantSandbox := []string{"sandbox", "-c", `sandbox_mode="read-only"`, "--", "true"}
	if !slices.Equal(st.Calls[0], wantSandbox) {
		t.Errorf("sandbox call = %v, want %v", st.Calls[0], wantSandbox)
	}
	wantExec := []string{"exec", "--json", "--trust", "--enable", "hooks", "--dangerously-bypass-hook-trust", "-m", "gpt-6-luna", "-c", `sandbox_mode="read-only"`, "-c", `approval_policy="never"`, opening + "env " + envFile}
	if !slices.Equal(st.Calls[1], wantExec) {
		t.Errorf("exec call = %v, want %v", st.Calls[1], wantExec)
	}

	// Verify child environment: nested vars stripped, user vars & Launch.Env preserved.
	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("read env file: %v", err)
	}
	envLines := strings.Split(string(data), "\n")
	for _, name := range nestedEnv {
		if name == "CLAUDECODE" {
			continue
		}
		if slices.Contains(envLines, name+"=outer-value") {
			t.Errorf("nested variable %s leaked into session", name)
		}
	}
	for _, want := range []string{"OPENAI_API_KEY=sk-user-key", "MY_VAR=from-launch", "CLAUDECODE=explicit-override", "CODEX_SESSION_ID=" + r.ID} {
		if !slices.Contains(envLines, want) {
			t.Errorf("session env missing %q", want)
		}
	}

	// Verify resume keeps saved model, permission and env.
	envFile2 := filepath.Join(t.TempDir(), "env2.txt")
	r2, err := s.harness.Send(ctx, r, "env "+envFile2)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	waitForState(t, s.harness, r2, session.Ended)
	data2, err := os.ReadFile(envFile2)
	if err != nil {
		t.Fatalf("read env2 file: %v", err)
	}
	if !strings.Contains(string(data2), "MY_VAR=from-launch\n") {
		t.Errorf("resumed session lost Launch.Env MY_VAR")
	}
	st, err = readStandInState(s.stateFile)
	if err != nil {
		t.Fatalf("readStandInState: %v", err)
	}
	lastCall := st.Calls[len(st.Calls)-1]
	wantResume := []string{"exec", "resume", "--json", "--trust", "--enable", "hooks", "--dangerously-bypass-hook-trust", "-m", "gpt-6-luna", "-c", `sandbox_mode="read-only"`, "-c", `approval_policy="never"`, r.ID, opening + "env " + envFile2}
	if !slices.Equal(lastCall, wantResume) {
		t.Errorf("resume call = %v, want %v", lastCall, wantResume)
	}

	// Leading-dash prompt succeeds (protected by opening prefix).
	rDash, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "-c foo"})
	if err != nil {
		t.Fatalf("Start with leading-dash prompt failed: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, rDash) })
	waitForState(t, s.harness, rDash, session.Ended)

	// Invalid permission, invalid model, empty prompt, and oversized prompt are refused.
	for _, bad := range []session.Launch{
		{Dir: s.dir, Prompt: "work", Permission: "bogus"},
		{Dir: s.dir, Prompt: "work", Model: "-danger"},
		{Dir: s.dir, Prompt: "work", Model: "bad model"},
		{Dir: s.dir, Prompt: "work", Model: "bad\nmodel"},
		{Dir: s.dir, Prompt: "   "},
		{Dir: s.dir, Prompt: strings.Repeat("x", maxPrompt)},
	} {
		if _, err := s.harness.Start(ctx, bad); err == nil {
			t.Errorf("expected Start to refuse %+v", bad)
		}
	}
}

func TestDangerFullAccessSkipsBwrapSandboxCheck(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	// PreflightPermission skips bwrap under danger-full-access, while still
	// failing under workspace-write in brokenDir.
	if err := s.harness.PreflightPermission(ctx, s.brokenDir, "danger-full-access"); err != nil {
		t.Fatalf("PreflightPermission(danger-full-access) in brokenDir: %v", err)
	}
	if err := s.harness.PreflightPermission(ctx, s.brokenDir, "workspace-write"); err == nil {
		t.Fatal("PreflightPermission(workspace-write) in brokenDir succeeded, want error")
	}

	// brokenDir fails `codex sandbox`, but explicit danger-full-access opts out
	// of bwrap and checks only binary/version, passing --dangerously-bypass-approvals-and-sandbox.
	r, err := s.harness.Start(ctx, session.Launch{
		Dir:        s.brokenDir,
		Permission: "danger-full-access",
		Prompt:     "answer",
	})
	if err != nil {
		t.Fatalf("Start with danger-full-access in brokenDir: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
	waitForState(t, s.harness, r, session.Ended)

	r2, err := s.harness.Send(ctx, r, "answer")
	if err != nil {
		t.Fatalf("Send with danger-full-access in brokenDir: %v", err)
	}
	waitForState(t, s.harness, r2, session.Ended)

	st, err := readStandInState(s.stateFile)
	if err != nil {
		t.Fatalf("readStandInState: %v", err)
	}
	wantStart := []string{"exec", "--json", "--trust", "--enable", "hooks", "--dangerously-bypass-hook-trust", "--dangerously-bypass-approvals-and-sandbox", opening + "answer"}
	wantResume := []string{"exec", "resume", "--json", "--trust", "--enable", "hooks", "--dangerously-bypass-hook-trust", "--dangerously-bypass-approvals-and-sandbox", r.ID, opening + "answer"}
	if !slices.ContainsFunc(st.Calls, func(c []string) bool { return slices.Equal(c, wantStart) }) {
		t.Errorf("calls %v missing danger-full-access start %v", st.Calls, wantStart)
	}
	if !slices.ContainsFunc(st.Calls, func(c []string) bool { return slices.Equal(c, wantResume) }) {
		t.Errorf("calls %v missing danger-full-access resume %v", st.Calls, wantResume)
	}
}

func TestStateOutsideWorktreePermissionsAndGitClean(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	r, err := s.harness.Start(ctx, session.Launch{
		Dir:        s.dir,
		Permission: "workspace-write",
		Prompt:     "work",
		Env:        map[string]string{"SECRET": "value"},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })

	// No .spindle directory created inside the agent-writable worktree.
	if _, err := os.Stat(filepath.Join(s.dir, ".spindle")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("trusted state must not live inside worktree .spindle: %v", err)
	}

	// State lives under <git-common-dir>/spindle/codex/<hash>/ with mode 0700.
	stateDir := s.stateDir(t)
	wantPrefix := filepath.Join(s.root, ".git", "spindle", Name)
	if !strings.HasPrefix(stateDir, wantPrefix+string(filepath.Separator)) {
		t.Errorf("stateDir = %q, want under %q", stateDir, wantPrefix)
	}
	for _, d := range []string{wantPrefix, stateDir, jobsDirOf(stateDir), sessionsDirOf(stateDir)} {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatalf("stat %s: %v", d, err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Errorf("dir %s mode = %o, want 0700", d, info.Mode().Perm())
		}
	}
	recPath := filepath.Join(sessionsDirOf(stateDir), r.ID+".json")
	if info, err := os.Stat(recPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("session record mode = %v, %v; want 0600", info, err)
	}

	// `git clean -fdx` in the worktree must not drop live session state.
	testutil.RunGit(t, s.dir, "clean", "-fdx")
	found, err := s.harness.Find(ctx, s.dir)
	if err != nil || !slices.Equal(found, []session.Ref{r}) {
		t.Errorf("after git clean -fdx, Find = %+v, %v; want [%+v]", found, err, r)
	}
	if err := s.harness.Stop(ctx, r); err != nil {
		t.Fatalf("Stop after git clean -fdx: %v", err)
	}
}

func TestSendResumeNoRollout(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "no-rollout"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := s.harness.Stop(ctx, r); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	_, err = s.harness.Send(ctx, r, "work")
	if err == nil {
		t.Fatal("expected Send to fail when rollout is missing")
	}
	if !strings.Contains(err.Error(), "no rollout found") {
		t.Errorf("Send error = %q, want 'no rollout found'", err)
	}
	found, err := s.harness.Find(ctx, s.dir)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(found) != 0 {
		t.Errorf("expected no live sessions after failed resume, got %v", found)
	}
}

func TestSendForksNewSessionID(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "answer"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForState(t, s.harness, r, session.Ended)

	next, err := s.harness.Send(ctx, r, "fork-on-resume")
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, next) })
	if next.ID == r.ID {
		t.Fatalf("expected forked session ID to differ from %s", r.ID)
	}
	obs, err := s.harness.Observe(ctx, []session.Ref{r, next})
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if obs[r].State != session.Ended || obs[next].State != session.Working {
		t.Errorf("got %+v, want old=Ended and new=Working", obs)
	}
}

func TestSendConcurrentSymlinkAndRealPath(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	link := s.dir + "-link"
	if err := os.Symlink(s.dir, link); err != nil {
		t.Skipf("symlink: %v", err)
	}

	r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "answer"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForState(t, s.harness, r, session.Ended)

	targets := []session.Ref{
		{Harness: Name, ID: r.ID, Dir: s.dir},
		{Harness: Name, ID: r.ID, Dir: link},
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	refs := make([]session.Ref, 2)
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			refs[i], errs[i] = s.harness.Send(ctx, targets[i], "work")
		}(i)
	}
	wg.Wait()
	for _, ref := range refs {
		if ref.ID != "" {
			t.Cleanup(func() { _ = s.harness.Stop(ctx, ref) })
		}
	}

	okCount := 0
	for _, err := range errs {
		if err == nil {
			okCount++
		}
	}
	if okCount != 1 {
		t.Errorf("expected exactly 1 concurrent Send (real vs symlink) to succeed, got %d (errs=%v)", okCount, errs)
	}
	found, err := s.harness.Find(ctx, s.dir)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(found) != 1 {
		t.Errorf("expected 1 live session, got %v", found)
	}
}

func TestSendUnknownIDLeavesNoLockFile(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "answer"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitForState(t, s.harness, r, session.Ended)

	for _, id := range []string{"unknown-1", "unknown-2"} {
		if _, err := s.harness.Send(ctx, session.Ref{Harness: Name, ID: id, Dir: s.dir}, "work"); err == nil {
			t.Errorf("Send(%s) succeeded", id)
		}
	}
	entries, err := os.ReadDir(sessionsDirOf(s.stateDir(t)))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".lock") {
			t.Errorf("unexpected per-ID lock file leaked: %s", e.Name())
		}
	}
}

func TestCrashRecoveryWithoutSessionRecord(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	// Start a read-only session and remove sessions/<id>.json to simulate caller
	// SIGKILL after thread.started and before writeSession.
	r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Permission: "read-only", Prompt: "work"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })

	if err := os.Remove(filepath.Join(sessionsDirOf(s.stateDir(t)), r.ID+".json")); err != nil {
		t.Fatalf("remove session record: %v", err)
	}

	found, err := s.harness.Find(ctx, s.dir)
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if !slices.Equal(found, []session.Ref{r}) {
		t.Errorf("Find = %+v, want [%+v]", found, r)
	}

	obs, err := s.harness.Observe(ctx, []session.Ref{r})
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if obs[r].State != session.Working {
		t.Errorf("Observe = %+v, want Working", obs[r])
	}

	if err := s.harness.Stop(ctx, r); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	obs, err = s.harness.Observe(ctx, []session.Ref{r})
	if err != nil {
		t.Fatalf("Observe after Stop: %v", err)
	}
	if obs[r].State != session.Ended {
		t.Errorf("Observe after Stop = %+v, want Ended", obs[r])
	}

	// Send must fail closed (never silently escalate read-only to workspace-write).
	if _, err := s.harness.Send(ctx, r, "work"); err == nil || !strings.Contains(err.Error(), "no saved metadata") {
		t.Errorf("Send on crash-recovered session without metadata returned %v, want fail-closed error", err)
	}
}

func TestStartAndSendCancelledOrCorruptStopsOrphanJob(t *testing.T) {
	t.Run("Start cancelled while waiting for thread.started", func(t *testing.T) {
		s := newScene(t)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		_, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "slow-before-thread"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Start returned %v, want context.DeadlineExceeded", err)
		}
		jList, err := jobs.List(jobsDirOf(s.stateDir(t)))
		if err != nil {
			t.Fatalf("jobs.List: %v", err)
		}
		for _, j := range jList {
			if jobs.Alive(j) {
				t.Errorf("orphan job %s is still alive after cancelled Start", j.ID)
			}
		}
	})

	t.Run("Send cancelled while waiting for thread.started stops orphan job", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(context.Background(), session.Launch{Dir: s.dir, Prompt: "answer"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitForState(t, s.harness, r, session.Ended)

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err = s.harness.Send(ctx, r, "slow-before-thread")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Send returned %v, want context.DeadlineExceeded", err)
		}
		jList, err := jobs.List(jobsDirOf(s.stateDir(t)))
		if err != nil {
			t.Fatalf("jobs.List: %v", err)
		}
		for _, j := range jList {
			if jobs.Alive(j) {
				t.Errorf("orphan job %s is still alive after cancelled Send", j.ID)
			}
		}
	})

	t.Run("corrupt JSON before thread.started stops job", func(t *testing.T) {
		s := newScene(t)
		_, err := s.harness.Start(context.Background(), session.Launch{Dir: s.dir, Prompt: "corrupt-before-thread"})
		if err == nil || !strings.Contains(err.Error(), "corrupt event stream") {
			t.Fatalf("Start returned %v, want corrupt event stream error", err)
		}
		jList, err := jobs.List(jobsDirOf(s.stateDir(t)))
		if err != nil {
			t.Fatalf("jobs.List: %v", err)
		}
		for _, j := range jList {
			if jobs.Alive(j) {
				t.Errorf("orphan job %s is still alive after corrupt Start", j.ID)
			}
		}
	})

	t.Run("exit before thread.started reports stderr diagnostics", func(t *testing.T) {
		s := newScene(t)
		_, err := s.harness.Start(context.Background(), session.Launch{Dir: s.dir, Prompt: "exit-before-thread"})
		if err == nil || !strings.Contains(err.Error(), "fatal startup failure") {
			t.Fatalf("Start returned %v, want startup failure message", err)
		}
	})
}

func TestCorruptStoreFilesReturnErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("corrupt session record", func(t *testing.T) {
		s := newScene(t)
		sDir := sessionsDirOf(s.stateDir(t))
		if err := os.MkdirAll(sDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sDir, "bad-id.json"), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.harness.Find(ctx, s.dir); err == nil {
			t.Error("Find succeeded despite corrupt session record")
		}
		if _, err := s.harness.Observe(ctx, []session.Ref{{Harness: Name, ID: "bad-id", Dir: s.dir}}); err == nil {
			t.Error("Observe succeeded despite corrupt session record")
		}
	})

	t.Run("corrupt job record", func(t *testing.T) {
		s := newScene(t)
		jDir := jobsDirOf(s.stateDir(t))
		if err := os.MkdirAll(jDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(jDir, "j123.json"), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.harness.Find(ctx, s.dir); err == nil {
			t.Error("Find succeeded despite corrupt job record")
		}
		if _, err := s.harness.Observe(ctx, []session.Ref{{Harness: Name, ID: "any", Dir: s.dir}}); err == nil {
			t.Error("Observe succeeded despite corrupt job record")
		}
	})
}

func TestInvalidSessionIDsAndOpenCommandEscaping(t *testing.T) {
	h := New()
	badIDs := []string{
		"",
		".",
		"..",
		"../evil",
		".hidden",
		"foo.tmp-1",
		"foo.bar",
		"-c",
		"--dangerously-bypass-approvals-and-sandbox",
		"abc; rm -rf /",
		"$(id)",
		strings.Repeat("a", 129),
	}
	for _, id := range badIDs {
		if validSessionID(id) {
			t.Errorf("validSessionID(%q) = true, want false", id)
		}
	}
	for _, id := range []string{sampleThreadID, "t1", "abc_123-XYZ"} {
		if !validSessionID(id) {
			t.Errorf("validSessionID(%q) = false, want true", id)
		}
	}

	// OpenCommand must single-quote unsafe IDs against shell injection.
	t.Setenv("CODEX_HOME", "")
	if got, want := h.OpenCommand(session.Ref{Harness: Name, ID: sampleThreadID}), "codex resume "+sampleThreadID; got != want {
		t.Errorf("OpenCommand(safe) = %q, want %q", got, want)
	}
	if got, want := h.OpenCommand(session.Ref{Harness: Name, ID: "abc; rm -rf /"}), "codex resume 'abc; rm -rf /'"; got != want {
		t.Errorf("OpenCommand(semicolon) = %q, want %q", got, want)
	}
	if got, want := h.OpenCommand(session.Ref{Harness: Name, ID: "$(id)'x"}), `codex resume '$(id)'\''x'`; got != want {
		t.Errorf("OpenCommand(subshell) = %q, want %q", got, want)
	}

	t.Setenv("CODEX_HOME", "/tmp/it's codex")
	want := `CODEX_HOME='/tmp/it'\''s codex' codex resume ` + sampleThreadID
	if got := h.OpenCommand(session.Ref{Harness: Name, ID: sampleThreadID}); got != want {
		t.Errorf("OpenCommand with CODEX_HOME = %q, want %q", got, want)
	}
}

func TestNonGitDirRefusedOnStartAllowedOnRead(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)
	nonGit := t.TempDir()

	if _, err := s.harness.Start(ctx, session.Launch{Dir: nonGit, Prompt: "work"}); err == nil || !strings.Contains(err.Error(), "git repository") {
		t.Errorf("Start in non-git dir returned %v, want git repository error", err)
	}
	refs, err := s.harness.Find(ctx, nonGit)
	if err != nil || len(refs) != 0 {
		t.Errorf("Find in non-git dir = %v, %v; want empty, nil", refs, err)
	}
	r := session.Ref{Harness: Name, ID: sampleThreadID, Dir: nonGit}
	obs, err := s.harness.Observe(ctx, []session.Ref{r})
	if err != nil || obs[r].State != session.Missing {
		t.Errorf("Observe in non-git dir = %v, %v; want Missing, nil", obs, err)
	}
	if err := s.harness.Stop(ctx, r); err != nil {
		t.Errorf("Stop in non-git dir = %v, want nil", err)
	}
	if _, err := s.harness.Send(ctx, r, "work"); err == nil {
		t.Errorf("Send in non-git dir succeeded, want error")
	}
}

func TestDecodeHookErrors(t *testing.T) {
	h := New()
	if in, err := h.DecodeHook(session.HookStart, []byte(codexStopPayload)); err == nil {
		t.Errorf("HookStart accepted Stop payload as %+v", in)
	}
	if in, err := h.DecodeHook(session.HookStop, []byte(codexStartPayload)); err == nil {
		t.Errorf("HookStop accepted SessionStart payload as %+v", in)
	}
	if in, err := h.DecodeHook("unknown-event", []byte(codexStartPayload)); err == nil {
		t.Errorf("unknown event accepted payload as %+v", in)
	}
}

func TestSessionIDPreference(t *testing.T) {
	h := New()
	got := h.SessionID(func(k string) string {
		switch k {
		case "CODEX_SESSION_ID":
			return "parent-root-session"
		case "CODEX_THREAD_ID":
			return "subagent-thread"
		default:
			return ""
		}
	})
	if got != "parent-root-session" {
		t.Errorf("SessionID = %q, want parent-root-session", got)
	}
	got = h.SessionID(func(k string) string {
		if k == "CODEX_THREAD_ID" {
			return "only-thread"
		}
		return ""
	})
	if got != "only-thread" {
		t.Errorf("SessionID fallback = %q, want only-thread", got)
	}
	if got := h.SessionID(func(string) string { return "" }); got != "" {
		t.Errorf("SessionID outside session = %q, want empty", got)
	}
}

func TestSessionRecordRoundTrip(t *testing.T) {
	rec := sessionRecord{
		Version:    sessionRecordVersion,
		ID:         sampleThreadID,
		JobID:      "j1abc",
		Dir:        "/work",
		Name:       "task",
		Model:      "gpt-6-luna",
		Permission: "workspace-write",
		Env:        map[string]string{"K": "V"},
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var got sessionRecord
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != rec.ID || got.JobID != rec.JobID || got.Env["K"] != "V" {
		t.Errorf("roundtrip mismatch: %+v", got)
	}
}

func waitForState(t *testing.T, h session.Harness, r session.Ref, want session.State) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := h.Observe(context.Background(), []session.Ref{r})
		if err == nil && got[r].State == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %v (last got=%+v err=%v)", want, got, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitForObserveError(t *testing.T, h session.Harness, r session.Ref) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := h.Observe(context.Background(), []session.Ref{r})
		if err != nil {
			return
		}
		if got[r].State != session.Working {
			t.Fatalf("expected Observe error, got state %+v", got[r])
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for Observe error (still %+v)", got[r])
		}
		time.Sleep(20 * time.Millisecond)
	}
}
