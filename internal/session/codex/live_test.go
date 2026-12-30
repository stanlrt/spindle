//go:build unix

package codex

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

// liveEnv opts into running real Codex CLI sessions. Normal `go test` runs
// never start real sessions.
const liveEnv = "SPINDLE_LIVE_CODEX"

type livePermissionHarness struct {
	*harness
	permission string
}

func (p livePermissionHarness) Preflight(ctx context.Context, dir string) error {
	return p.harness.PreflightPermission(ctx, dir, p.permission)
}

// TestLiveContract runs the session.Harness contract test against the real
// `codex` binary on PATH. It skips unless SPINDLE_LIVE_CODEX=1 is set.
//
// Optional:
//   - SPINDLE_LIVE_CODEX_PERMISSION: sandbox/permission mode (defaults to "workspace-write").
//   - SPINDLE_LIVE_CODEX_MODEL: model flag passed to codex (defaults to codex default).
func TestLiveContract(t *testing.T) {
	if os.Getenv(liveEnv) != "1" {
		t.Skipf("set %s=1 to run live Codex CLI contract tests", liveEnv)
	}

	permission := cmp.Or(os.Getenv("SPINDLE_LIVE_CODEX_PERMISSION"), defaultSandbox)
	model := os.Getenv("SPINDLE_LIVE_CODEX_MODEL")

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

	h := livePermissionHarness{harness: liveTestHarness(), permission: permission}
	if err := h.Preflight(context.Background(), baseRepo); err != nil {
		t.Fatalf("codex preflight (%s) failed in %s: %v", permission, baseRepo, err)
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
				Name:       "spindle-live-codex",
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
				{
					Event:   session.HookPreToolUse,
					Payload: codexPreToolUsePayload,
					Want:    session.HookInput{SessionID: sampleThreadID, Dir: "/w"},
				},
			},
		}
	})
}
