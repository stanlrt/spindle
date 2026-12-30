//go:build unix

package agy

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/sessiontest"
	"github.com/stanlrt/spindle/internal/testutil"
)

// liveEnv opts into running real Antigravity CLI sessions. Normal `go test`
// runs never start real sessions.
const liveEnv = "SPINDLE_LIVE_AGY"

// TestLiveContract runs the session.Harness contract test against the real
// `agy` binary on PATH. It skips unless SPINDLE_LIVE_AGY=1 is set.
//
// Optional:
//   - SPINDLE_LIVE_AGY_MODEL: model flag passed to agy (defaults to agy default).
//   - SPINDLE_LIVE_AGY_PERMISSION: permission mode (defaults to "dangerously-skip-permissions").
func TestLiveContract(t *testing.T) {
	if os.Getenv(liveEnv) != "1" {
		t.Skipf("set %s=1 to run live Antigravity CLI contract tests", liveEnv)
	}

	model := os.Getenv("SPINDLE_LIVE_AGY_MODEL")
	permission := cmp.Or(os.Getenv("SPINDLE_LIVE_AGY_PERMISSION"), defaultPermission)

	baseRepo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(baseRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, baseRepo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(baseRepo, "README.md"), []byte("scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, baseRepo, "add", "README.md")
	testutil.RunGit(t, baseRepo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "init")

	h := liveTestHarness()
	if err := h.Preflight(context.Background(), baseRepo); err != nil {
		t.Fatalf("agy preflight failed in %s: %v", baseRepo, err)
	}

	sessiontest.Run(t, func(t *testing.T) sessiontest.Subject {
		workDir := filepath.Join(t.TempDir(), "wt")
		testutil.RunGit(t, baseRepo, "worktree", "add", "-q", "--detach", workDir, "HEAD")
		t.Cleanup(func() {
			testutil.RunGit(t, baseRepo, "worktree", "remove", "--force", workDir)
		})
		return sessiontest.Subject{
			Harness: h,
			Launch: session.Launch{
				Name:       "spindle-live-agy",
				Dir:        workDir,
				Model:      model,
				Permission: permission,
			},
			Works:   "Run the shell command `sleep 300` and wait for it to finish. Do not finish early.",
			Answers: "Reply with the single word ok and stop.",
			WritesEnv: func(file string) string {
				return fmt.Sprintf("Run the shell command `env > %q` and then reply with ok.", file)
			},
			ListDelay: 2 * time.Second,
			Timeout:   2 * time.Minute,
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
