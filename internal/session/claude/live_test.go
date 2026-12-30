//go:build unix

package claude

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

// liveEnv opts into running real Claude Code CLI sessions. Normal `go test`
// runs never start real sessions.
const liveEnv = "SPINDLE_LIVE_CLAUDE"

// TestLiveContract runs the session.Harness contract test against the real
// `claude` binary on PATH. It skips unless SPINDLE_LIVE_CLAUDE=1 is set and an
// isolated trusted scratch target is supplied via one of:
//   - SPINDLE_LIVE_CLAUDE_DIR: an existing trusted scratch git checkout (never
//     the user's working spindle repository).
//   - SPINDLE_LIVE_CLAUDE_TRUSTED_PARENT: a trusted parent directory under
//     which this test creates and cleans up an isolated scratch git repo.
//
// Optional:
//   - SPINDLE_LIVE_CLAUDE_MODEL: model flag passed to claude (defaults to "haiku").
func TestLiveContract(t *testing.T) {
	if os.Getenv(liveEnv) != "1" {
		t.Skipf("set %s=1 to run live Claude Code contract tests", liveEnv)
	}
	baseRepo := os.Getenv("SPINDLE_LIVE_CLAUDE_DIR")
	if baseRepo == "" {
		parent := os.Getenv("SPINDLE_LIVE_CLAUDE_TRUSTED_PARENT")
		if parent == "" {
			t.Skip("set SPINDLE_LIVE_CLAUDE_DIR or SPINDLE_LIVE_CLAUDE_TRUSTED_PARENT to an isolated trusted directory")
		}
		scratch, err := os.MkdirTemp(parent, "spindle-live-contract-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(scratch) })
		baseRepo = filepath.Join(scratch, "repo")
		if err := os.MkdirAll(baseRepo, 0o755); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, baseRepo, "init", "-q", "-b", "main")
		if err := os.WriteFile(filepath.Join(baseRepo, "README.md"), []byte("scratch\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, baseRepo, "add", "README.md")
		testutil.RunGit(t, baseRepo, "commit", "-q", "-m", "init")
	}
	h := New()
	if err := h.Preflight(context.Background(), baseRepo); err != nil {
		t.Fatalf("claude preflight failed in %s: %v", baseRepo, err)
	}
	model := cmp.Or(os.Getenv("SPINDLE_LIVE_CLAUDE_MODEL"), "haiku")

	sessiontest.Run(t, func(t *testing.T) sessiontest.Subject {
		workDir := filepath.Join(t.TempDir(), "wt")
		testutil.RunGit(t, baseRepo, "worktree", "add", "--detach", workDir, "HEAD")
		t.Cleanup(func() {
			testutil.RunGit(t, baseRepo, "worktree", "remove", "--force", workDir)
		})
		untrusted := filepath.Join(t.TempDir(), "untrusted")
		if err := os.MkdirAll(untrusted, 0o755); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, untrusted, "init", "-q", "-b", "main")
		return sessiontest.Subject{
			Harness: h,
			Launch: session.Launch{
				Name:       "spindle-live-contract",
				Dir:        workDir,
				Model:      model,
				Permission: "auto",
			},
			Works:   "Run the bash command `sleep 300` and wait for it to finish. Do not finish early.",
			Answers: "Reply with the single word ok and stop.",
			WritesEnv: func(file string) string {
				return fmt.Sprintf("Run the bash command `env > %q` and then reply with ok.", file)
			},
			OpenName:  shortID,
			ListDelay: 10 * time.Second,
			Untrusted: untrusted,
			Timeout:   2 * time.Minute,
			Hooks: []sessiontest.Hook{
				{Event: session.HookStart, Payload: startPayload, Want: session.HookInput{SessionID: fullID, Source: "startup", Dir: "/w"}},
				{Event: session.HookStop, Payload: stopPayload, Want: session.HookInput{
					SessionID: fullID, Dir: "/w", Background: []string{"./slow.sh a 45", "count the files"},
				}},
			},
		}
	})
}
