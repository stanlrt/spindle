//go:build unix

package agy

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
	testProgramEnv   = "SPINDLE_AGY_TEST_PROGRAM"
	testSuperviseEnv = "SPINDLE_AGY_TEST_SUPERVISE"
)

func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()

	if filepath.Base(os.Args[0]) == "agy" {
		os.Exit(standIn(os.Args[1:]))
	}
	if os.Getenv(testSuperviseEnv) == "1" {
		os.Unsetenv(testSuperviseEnv)
		n := len(os.Args)
		if n < 3 {
			fmt.Fprintln(os.Stderr, "agy test supervisor: want <jobs-dir> <id>")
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
	h := newHarness("agy")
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
	root      string
	dir       string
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
	program := filepath.Join(binDir, "agy")
	if err := os.Symlink(exe, program); err != nil {
		t.Fatal(err)
	}
	root, work := initRepoWithWorktree(t, filepath.Join(base, "repo"))

	stateFile := filepath.Join(base, "standin-state.json")
	t.Setenv(standInStateFileEnv, stateFile)

	return &scene{
		t:         t,
		root:      root,
		dir:       work,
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
	sampleConvID         = "7402f5c5-986a-4d45-b008-3b7522de1e45"
	agyStartPayload      = `{"conversationId":"` + sampleConvID + `","cwd":"/w","hookEventName":"SessionStart","workspacePaths":["/w"]}`
	agyPreInvPayload     = `{"conversationId":"` + sampleConvID + `","cwd":"/w","hookEventName":"PreInvocation","invocationNum":0}`
	agyStopIdlePayload   = `{"conversationId":"` + sampleConvID + `","cwd":"/w","hookEventName":"Stop","fullyIdle":true,"continuationActive":false,"terminationReason":"NO_TOOL_CALL"}`
	agyStopBusyPayload   = `{"conversationId":"` + sampleConvID + `","cwd":"/w","hookEventName":"Stop","fullyIdle":false,"continuationActive":true}`
	agyPreToolUsePayload = `{"conversationId":"` + sampleConvID + `","cwd":"/w","hookEventName":"PreToolUse","toolCall":{"id":"tc1","name":"run_command","args":{"CommandLine":"echo hi","WaitMsBeforeAsync":5000}}}`
)

func TestContract(t *testing.T) {
	sessiontest.Run(t, func(t *testing.T) sessiontest.Subject {
		s := newScene(t)
		return sessiontest.Subject{
			Harness: s.harness,
			Launch:  session.Launch{Name: "contract", Dir: s.dir, Model: "test-model", Permission: "dangerously-skip-permissions"},
			Works:   "work",
			Answers: "answer",
			WritesEnv: func(file string) string {
				return "env " + file
			},
			ListDelay: 200 * time.Millisecond,
			CallerEnv: []string{
				testProgramEnv + "=" + s.program,
				standInStateFileEnv + "=" + s.stateFile,
			},
			Timeout: 15 * time.Second,
			Hooks: []sessiontest.Hook{
				{
					Event:   session.HookStart,
					Payload: agyStartPayload,
					Want:    session.HookInput{SessionID: sampleConvID, Source: "startup", Dir: "/w"},
				},
				{
					Event:   session.HookStart,
					Payload: agyPreInvPayload,
					Want:    session.HookInput{SessionID: sampleConvID, Source: "resume", Dir: "/w"},
				},
				{
					Event:   session.HookStop,
					Payload: agyStopIdlePayload,
					Want:    session.HookInput{SessionID: sampleConvID, Dir: "/w"},
				},
				{
					Event:   session.HookStop,
					Payload: agyStopBusyPayload,
					Want:    session.HookInput{SessionID: sampleConvID, Dir: "/w", Background: []string{"background task"}},
				},
				{
					Event:   session.HookPreToolUse,
					Payload: agyPreToolUsePayload,
					Want:    session.HookInput{SessionID: sampleConvID, Dir: "/w"},
				},
			},
		}
	})
}

func TestParseStream(t *testing.T) {
	bigText := strings.Repeat("a", 128*1024) // exceeds bufio.Scanner's 64 KiB cap
	cases := []struct {
		name       string
		input      string
		complete   bool
		wantID     string
		wantResult bool
		wantFailed bool
		wantDenied int
		wantBad    bool
		wantDiags  int
	}{
		{
			name: "clean turn with long line and stderr diagnostics",
			input: "[WARN] startup notice\n" +
				`{"event":"init","conversation_id":"c-1","init":{"model":"m","cwd":"/w","permission_mode":"bypass"}}` + "\n" +
				"spindle: systemd scope unavailable\n" +
				`{"event":"message","text":"` + bigText + `"}` + "\n" +
				`{"event":"result","result":{"conversation_id":"c-1","status":"SUCCESS","response":"ok","duration_seconds":1.2,"num_turns":1,"denied_actions":[]}}` + "\n",
			complete:   true,
			wantID:     "c-1",
			wantResult: true,
			wantDiags:  2,
		},
		{
			name: "result with denied actions",
			input: `{"event":"init","conversation_id":"c-2"}` + "\n" +
				`{"event":"result","result":{"conversation_id":"c-2","status":"SUCCESS","denied_actions":["run_command",{"tool":"write_file","reason":"denied"}]}}` + "\n",
			complete:   true,
			wantID:     "c-2",
			wantResult: true,
			wantDenied: 2,
		},
		{
			name: "result with ERROR status",
			input: `{"event":"init","conversation_id":"c-3"}` + "\n" +
				`{"event":"result","result":{"conversation_id":"c-3","status":"ERROR","error":"bad key"}}` + "\n",
			complete:   true,
			wantID:     "c-3",
			wantResult: true,
			wantFailed: true,
		},
		{
			name:     "partial trailing json ignored while live",
			input:    `{"event":"init","conversation_id":"c-4"}` + "\n" + `{"event":"res`,
			complete: false,
			wantID:   "c-4",
		},
		{
			name:     "partial trailing json is corrupt when complete",
			input:    `{"event":"init","conversation_id":"c-4"}` + "\n" + `{"event":"res`,
			complete: true,
			wantID:   "c-4",
			wantBad:  true,
		},
		{
			name:     "object missing event field is corrupt",
			input:    `{"foo":"bar"}` + "\n",
			complete: true,
			wantBad:  true,
		},
		{
			name:     "init missing conversation_id is corrupt",
			input:    `{"event":"init"}` + "\n",
			complete: true,
			wantBad:  true,
		},
		{
			name:     "trailing tokens after json object is corrupt",
			input:    `{"event":"result","result":{"status":"SUCCESS"}} junk` + "\n",
			complete: true,
			wantBad:  true,
		},
		{
			name:     "result null is corrupt",
			input:    `{"event":"init","conversation_id":"c-5"}` + "\n" + `{"event":"result","result":null}` + "\n",
			complete: true,
			wantID:   "c-5",
			wantBad:  true,
		},
		{
			name:     "result non-object is corrupt",
			input:    `{"event":"init","conversation_id":"c-6"}` + "\n" + `{"event":"result","result":"ok"}` + "\n",
			complete: true,
			wantID:   "c-6",
			wantBad:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseStream(strings.NewReader(tc.input), tc.complete)
			if err != nil {
				t.Fatalf("parseStream error: %v", err)
			}
			if got.conversationID != tc.wantID {
				t.Errorf("conversationID = %q, want %q", got.conversationID, tc.wantID)
			}
			if got.hasResult != tc.wantResult {
				t.Errorf("hasResult = %v, want %v", got.hasResult, tc.wantResult)
			}
			if got.resultFailed() != tc.wantFailed {
				t.Errorf("resultFailed = %v, want %v", got.resultFailed(), tc.wantFailed)
			}
			if len(got.deniedActions) != tc.wantDenied {
				t.Errorf("deniedActions = %v, want len %d", got.deniedActions, tc.wantDenied)
			}
			if (got.corruptErr != nil) != tc.wantBad {
				t.Errorf("corruptErr = %v, wantBad = %v", got.corruptErr, tc.wantBad)
			}
			if tc.wantDiags > 0 && len(got.diagnostics) != tc.wantDiags {
				t.Errorf("len(diagnostics) = %d, want %d", len(got.diagnostics), tc.wantDiags)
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

	t.Run("exit 0 with result SUCCESS is clean Ended", func(t *testing.T) {
		jDir, log := writeLog(t, `{"event":"init","conversation_id":"c1"}`+"\n"+`{"event":"result","result":{"status":"SUCCESS"}}`+"\n")
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: log})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || obs.Detail != "completed" {
			t.Errorf("got %+v, want Ended/completed", obs)
		}
	})

	t.Run("exit 0 with result null returns error", func(t *testing.T) {
		jDir, log := writeLog(t, `{"event":"init","conversation_id":"c1"}`+"\n"+`{"event":"result","result":null}`+"\n")
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: log}); err == nil {
			t.Errorf("expected error for result:null on exit 0, got %+v", obs)
		}
	})

	t.Run("exit 0 with corrupt JSON returns error", func(t *testing.T) {
		jDir, log := writeLog(t, `{"event":"init","conversation_id":"c1"}`+"\n{broken\n"+`{"event":"result","result":{"status":"SUCCESS"}}`+"\n")
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: log}); err == nil {
			t.Errorf("expected error for corrupt JSON on exit 0, got %+v", obs)
		}
	})

	t.Run("exit 0 without result returns error", func(t *testing.T) {
		jDir, log := writeLog(t, `{"event":"init","conversation_id":"c1"}`+"\n")
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: log}); err == nil {
			t.Errorf("expected error for missing result on exit 0, got %+v", obs)
		}
	})

	t.Run("non-SUCCESS status preserves topErrorMsg", func(t *testing.T) {
		jDir, log := writeLog(t, `{"event":"init","conversation_id":"c1"}`+"\n"+
			`{"event":"error","message":"backend unavailable"}`+"\n"+
			`{"event":"result","result":{"status":"FAILED"}}`+"\n")
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(1), Log: log})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || obs.Detail != "turn failed: status FAILED: backend unavailable" {
			t.Errorf("got %+v, want Ended / 'turn failed: status FAILED: backend unavailable'", obs)
		}
	})

	t.Run("non-zero exit after result preserves denied_actions", func(t *testing.T) {
		jDir, log := writeLog(t, `{"event":"init","conversation_id":"c1"}`+"\n"+
			`{"event":"result","result":{"status":"SUCCESS","denied_actions":["run_command"]}}`+"\n")
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(2), Log: log})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || obs.Detail != "exited 2 after result (denied actions: run_command)" {
			t.Errorf("got %+v, want Ended with exit 2 and denied actions", obs)
		}
	})

	t.Run("SIGKILL mid-JSON line reports Ended without result", func(t *testing.T) {
		jDir, log := writeLog(t, `{"event":"init","conversation_id":"c1"}`+"\n"+`{"event":"mess`)
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(137), Log: log})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || !strings.Contains(obs.Detail, "137") || !strings.Contains(obs.Detail, "truncated") {
			t.Errorf("got %+v, want Ended with exit 137 truncation detail", obs)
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

	t.Run("oom killed job reports Ended oom killed", func(t *testing.T) {
		jDir := t.TempDir()
		obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, OOMKilled: true, Log: filepath.Join(jDir, "j1.log")})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if obs.State != session.Ended || obs.Detail != "oom killed" {
			t.Errorf("got %+v, want Ended/oom killed", obs)
		}
	})

	t.Run("unreadable or missing log returns error", func(t *testing.T) {
		jDir := t.TempDir()
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: filepath.Join(jDir, "j1.log")}); err == nil {
			t.Errorf("expected error for missing log, got %+v", obs)
		}
	})

	t.Run("tampered job.Log escaping jobsDir is rejected", func(t *testing.T) {
		jDir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "j1.log")
		if err := os.WriteFile(outside, []byte(`{"event":"result","result":{"status":"SUCCESS"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if obs, err := observeJob(jDir, jobs.Job{ID: "j1", Ended: &now, ExitCode: intPtr(0), Log: outside}); err == nil {
			t.Errorf("expected error for tampered job.Log escaping jDir, got %+v", obs)
		}
	})
}

func TestObserveViaStandInEndStates(t *testing.T) {
	ctx := context.Background()

	t.Run("stderr bracket lines before and after init still complete cleanly", func(t *testing.T) {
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

	t.Run("denied_actions surfaced in Detail", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "denied-actions"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForState(t, s.harness, r, session.Ended)
		got, err := s.harness.Observe(ctx, []session.Ref{r})
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		if !strings.Contains(got[r].Detail, "denied actions") || !strings.Contains(got[r].Detail, "run_command") {
			t.Errorf("detail = %q, want denied actions mentioning run_command", got[r].Detail)
		}
	})

	t.Run("result error reported with message", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "result-error"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForState(t, s.harness, r, session.Ended)
		got, err := s.harness.Observe(ctx, []session.Ref{r})
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		if !strings.Contains(got[r].Detail, "quota exceeded") {
			t.Errorf("detail = %q, want quota exceeded", got[r].Detail)
		}
	})

	t.Run("exit 0 with FAILED status reports failure", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "result-failed-status"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForState(t, s.harness, r, session.Ended)
		got, err := s.harness.Observe(ctx, []session.Ref{r})
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		if !strings.Contains(got[r].Detail, "FAILED") {
			t.Errorf("detail = %q, want FAILED status", got[r].Detail)
		}
	})

	t.Run("corrupt JSON on exit 0 returns Observe error", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "corrupt-exit-0"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForObserveError(t, s.harness, r)
	})

	t.Run("missing result event on exit 0 returns Observe error", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "no-result-exit-0"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
		waitForObserveError(t, s.harness, r)
	})
}

func TestPreflight(t *testing.T) {
	ctx := context.Background()

	t.Run("good version and dir", func(t *testing.T) {
		s := newScene(t)
		if err := s.harness.Preflight(ctx, s.dir); err != nil {
			t.Errorf("Preflight: %v", err)
		}
	})

	t.Run("old version returns SetupError", func(t *testing.T) {
		s := newScene(t)
		t.Setenv(standInVersionEnv, "1.5.9")
		err := s.harness.Preflight(ctx, s.dir)
		var setup *session.SetupError
		if !errors.As(err, &setup) {
			t.Fatalf("Preflight returned %v, want *session.SetupError", err)
		}
		if !strings.Contains(setup.Reason, "1.5.9") || setup.Fix == "" {
			t.Errorf("unexpected SetupError: %#v", setup)
		}
	})

	t.Run("missing binary returns SetupError", func(t *testing.T) {
		for _, prog := range []string{"no-such-agy-binary-in-path", filepath.Join(t.TempDir(), "no-such-agy")} {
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
		t.Setenv(standInRawVersionEnv, "agy unknown")
		err := s.harness.Preflight(ctx, s.dir)
		if err == nil {
			t.Fatal("expected error")
		}
		var setup *session.SetupError
		if errors.As(err, &setup) {
			t.Errorf("expected ordinary error, got SetupError: %v", setup)
		}
	})

	t.Run("version timeout is ordinary error", func(t *testing.T) {
		s := newScene(t)
		s.harness.limit = 100 * time.Millisecond
		t.Setenv(standInSleepEnv, "2s")
		err := s.harness.Preflight(ctx, s.dir)
		if err == nil {
			t.Fatal("expected timeout error")
		}
		var setup *session.SetupError
		if errors.As(err, &setup) {
			t.Errorf("timeout must not be SetupError: %v", setup)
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

func TestLaunchArgsPermissionsEnvAndValidation(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	for _, name := range nestedEnv {
		t.Setenv(name, "outer-value")
	}
	const (
		userEnvName = "GEMINI_API_KEY"
		userEnvVal  = "user-key"
	)
	t.Setenv(userEnvName, userEnvVal)

	envFile := filepath.Join(t.TempDir(), "env.txt")
	l := session.Launch{
		Name:       "task-1",
		Dir:        s.dir,
		Model:      "test-model",
		Permission: "accept-edits",
		Prompt:     "env " + envFile,
		Env:        map[string]string{"MY_VAR": "from-launch", "CLAUDECODE": "explicit-override"},
	}
	r, err := s.harness.Start(ctx, l)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })
	waitForState(t, s.harness, r, session.Ended)

	st, err := readStandInState(s.stateFile)
	if err != nil {
		t.Fatalf("readStandInState: %v", err)
	}
	if len(st.Calls) != 2 {
		t.Fatalf("got %d calls %v, want 2 (--version + print)", len(st.Calls), st.Calls)
	}
	wantStart := []string{"--output-format", "stream-json", "--model", "test-model", "--mode", "accept-edits", "-p=" + opening + "env " + envFile}
	if !slices.Equal(st.Calls[1], wantStart) {
		t.Errorf("start call = %v, want %v", st.Calls[1], wantStart)
	}

	// Verify nested env stripped, user env & Launch.Env preserved.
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
	wantEnv := []string{
		userEnvName + "=" + userEnvVal,
		"MY_VAR=from-launch",
		"CLAUDECODE=explicit-override",
		"ANTIGRAVITY_CONVERSATION_ID=" + r.ID,
	}
	for _, want := range wantEnv {
		if !slices.Contains(envLines, want) {
			t.Errorf("session env missing %q", want)
		}
	}

	// Verify resume keeps saved model, permission, and env, and passes --conversation <id> -p=<prompt>.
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
	wantResume := []string{"--output-format", "stream-json", "--model", "test-model", "--mode", "accept-edits", "--conversation", r.ID, "-p=" + opening + "env " + envFile2}
	if !slices.Equal(lastCall, wantResume) {
		t.Errorf("resume call = %v, want %v", lastCall, wantResume)
	}

	// Verify all valid permission mappings.
	for perm, wantFlags := range map[string][]string{
		"":                             {"--dangerously-skip-permissions"},
		"dangerously-skip-permissions": {"--dangerously-skip-permissions"},
		"bypass":                       {"--dangerously-skip-permissions"},
		"auto":                         {"--mode", "auto"},
		"accept-edits":                 {"--mode", "accept-edits"},
		"plan":                         {"--mode", "plan"},
	} {
		_, gotFlags, err := permissionFlags(perm)
		if err != nil || !slices.Equal(gotFlags, wantFlags) {
			t.Errorf("permissionFlags(%q) = %v, %v; want %v, nil", perm, gotFlags, err, wantFlags)
		}
	}

	// Leading-dash prompt succeeds.
	rDash, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "-p foo"})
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
		{Dir: s.dir, Prompt: "   "},
		{Dir: s.dir, Prompt: strings.Repeat("x", maxPrompt)},
	} {
		if _, err := s.harness.Start(ctx, bad); err == nil {
			t.Errorf("expected Start to refuse %+v", bad)
		}
	}
}

func TestStateOutsideWorktreeAndGitClean(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "work"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })

	if _, err := os.Stat(filepath.Join(s.dir, ".spindle")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("trusted state must not live inside worktree .spindle: %v", err)
	}
	stateDir := s.stateDir(t)
	wantPrefix := filepath.Join(s.root, ".git", "spindle", Name)
	if !strings.HasPrefix(stateDir, wantPrefix+string(filepath.Separator)) {
		t.Errorf("stateDir = %q, want under %q", stateDir, wantPrefix)
	}
	for _, d := range []string{wantPrefix, stateDir, jobsDirOf(stateDir), sessionsDirOf(stateDir)} {
		info, err := os.Stat(d)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("dir %s mode = %v, %v; want 0700", d, info, err)
		}
	}

	testutil.RunGit(t, s.dir, "clean", "-fdx")
	found, err := s.harness.Find(ctx, s.dir)
	if err != nil || !slices.Equal(found, []session.Ref{r}) {
		t.Errorf("after git clean -fdx, Find = %+v, %v; want [%+v]", found, err, r)
	}
	if err := s.harness.Stop(ctx, r); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestSendConcurrentAndForkAndOrphanCleanup(t *testing.T) {
	ctx := context.Background()

	t.Run("fork on resume updates session id", func(t *testing.T) {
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
			t.Fatalf("expected forked id to differ from %s", r.ID)
		}
	})

	t.Run("concurrent send symlink vs real path allows only one", func(t *testing.T) {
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
			t.Errorf("expected exactly 1 concurrent Send to succeed, got %d (errs=%v)", okCount, errs)
		}
	})

	t.Run("cancelled start before init cleans up orphan job", func(t *testing.T) {
		s := newScene(t)
		tctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		_, err := s.harness.Start(tctx, session.Launch{Dir: s.dir, Prompt: "slow-before-init"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Start returned %v, want DeadlineExceeded", err)
		}
		jList, err := jobs.List(jobsDirOf(s.stateDir(t)))
		if err != nil {
			t.Fatalf("jobs.List: %v", err)
		}
		for _, j := range jList {
			if jobs.Alive(j) {
				t.Errorf("orphan job %s is still alive", j.ID)
			}
		}
	})

	t.Run("corrupt JSON before init cleans up orphan job", func(t *testing.T) {
		s := newScene(t)
		_, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "corrupt-before-init"})
		if err == nil || !strings.Contains(err.Error(), "corrupt event stream") {
			t.Fatalf("Start returned %v, want corrupt event stream error", err)
		}
		jList, err := jobs.List(jobsDirOf(s.stateDir(t)))
		if err != nil {
			t.Fatalf("jobs.List: %v", err)
		}
		for _, j := range jList {
			if jobs.Alive(j) {
				t.Errorf("orphan job %s is still alive", j.ID)
			}
		}
	})

	t.Run("exit before init surfaces stderr diagnostics", func(t *testing.T) {
		s := newScene(t)
		_, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "exit-before-init"})
		if err == nil || !strings.Contains(err.Error(), "fatal startup failure") {
			t.Fatalf("Start returned %v, want fatal startup failure", err)
		}
	})

	t.Run("cancelled send before init cleans up orphan job", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "answer"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		waitForState(t, s.harness, r, session.Ended)

		tctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		_, err = s.harness.Send(tctx, r, "slow-before-init")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Send returned %v, want DeadlineExceeded", err)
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
}

func TestSendResumeNoConversationAndUnknownID(t *testing.T) {
	ctx := context.Background()

	t.Run("resume missing conversation reports error and leaves no live sessions", func(t *testing.T) {
		s := newScene(t)
		r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Prompt: "no-conversation"})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := s.harness.Stop(ctx, r); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		_, err = s.harness.Send(ctx, r, "work")
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("Send returned %v, want conversation not found error", err)
		}
		found, err := s.harness.Find(ctx, s.dir)
		if err != nil || len(found) != 0 {
			t.Errorf("Find = %v, %v; want empty", found, err)
		}
	})

	t.Run("unknown ID leaves no per-ID lock file", func(t *testing.T) {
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
	})
}

func TestCrashRecoveryWithoutSessionRecord(t *testing.T) {
	ctx := context.Background()
	s := newScene(t)

	r, err := s.harness.Start(ctx, session.Launch{Dir: s.dir, Permission: "plan", Prompt: "work"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.harness.Stop(ctx, r) })

	if err := os.Remove(filepath.Join(sessionsDirOf(s.stateDir(t)), r.ID+".json")); err != nil {
		t.Fatalf("remove session record: %v", err)
	}

	found, err := s.harness.Find(ctx, s.dir)
	if err != nil || !slices.Equal(found, []session.Ref{r}) {
		t.Errorf("Find = %+v, %v; want [%+v]", found, err, r)
	}
	obs, err := s.harness.Observe(ctx, []session.Ref{r})
	if err != nil || obs[r].State != session.Working {
		t.Errorf("Observe = %+v, %v; want Working", obs, err)
	}
	if err := s.harness.Stop(ctx, r); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	obs, err = s.harness.Observe(ctx, []session.Ref{r})
	if err != nil || obs[r].State != session.Ended {
		t.Errorf("Observe after Stop = %+v, %v; want Ended", obs, err)
	}

	// Send must fail closed without escalating permission mode.
	if _, err := s.harness.Send(ctx, r, "work"); err == nil || !strings.Contains(err.Error(), "no saved metadata") {
		t.Errorf("Send on crash-recovered session without metadata returned %v, want fail-closed error", err)
	}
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
	r := session.Ref{Harness: Name, ID: sampleConvID, Dir: nonGit}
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

func TestOpenCommandSessionIDAndHookErrors(t *testing.T) {
	h := New()
	if got, want := h.OpenCommand(session.Ref{Harness: Name, ID: sampleConvID}), "agy --conversation "+sampleConvID; got != want {
		t.Errorf("OpenCommand(safe) = %q, want %q", got, want)
	}
	if got, want := h.OpenCommand(session.Ref{Harness: Name, ID: "abc; rm -rf /"}), "agy --conversation 'abc; rm -rf /'"; got != want {
		t.Errorf("OpenCommand(unsafe) = %q, want %q", got, want)
	}

	got := h.SessionID(func(k string) string {
		switch k {
		case "ANTIGRAVITY_ROOT_CONVERSATION_ID":
			return "root-id"
		case "ANTIGRAVITY_CONVERSATION_ID":
			return "subagent-id"
		default:
			return ""
		}
	})
	if got != "root-id" {
		t.Errorf("SessionID = %q, want root-id", got)
	}
	got = h.SessionID(func(k string) string {
		if k == "ANTIGRAVITY_CONVERSATION_ID" {
			return "only-conv-id"
		}
		return ""
	})
	if got != "only-conv-id" {
		t.Errorf("SessionID fallback = %q, want only-conv-id", got)
	}

	if in, err := h.DecodeHook(session.HookStart, []byte(agyStopIdlePayload)); err == nil {
		t.Errorf("HookStart accepted Stop payload as %+v", in)
	}
	if in, err := h.DecodeHook(session.HookStop, []byte(agyStartPayload)); err == nil {
		t.Errorf("HookStop accepted SessionStart payload as %+v", in)
	}
	if in, err := h.DecodeHook(session.HookPreToolUse, []byte(agyStopIdlePayload)); err == nil {
		t.Errorf("HookPreToolUse accepted Stop payload as %+v", in)
	}
	if in, err := h.DecodeHook("unknown-event", []byte(agyStartPayload)); err == nil {
		t.Errorf("unknown event accepted payload as %+v", in)
	}

	// Missing fullyIdle defaults to idle (no Background).
	in, err := h.DecodeHook(session.HookStop, []byte(`{"conversationId":"`+sampleConvID+`","cwd":"/w","hookEventName":"Stop"}`))
	if err != nil || len(in.Background) != 0 {
		t.Errorf("Stop without fullyIdle = %+v, %v; want empty Background", in, err)
	}
}

func TestSessionRecordRoundTrip(t *testing.T) {
	rec := sessionRecord{
		Version:    sessionRecordVersion,
		ID:         sampleConvID,
		JobID:      "j1abc",
		Dir:        "/work",
		Name:       "task",
		Model:      "test-model",
		Permission: "dangerously-skip-permissions",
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
