//go:build unix

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/session/claude"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

// liveClaudeEnv opts into running real Claude Code sessions from cmd/spindle.
const liveClaudeEnv = "SPINDLE_LIVE_CLAUDE"

// TestLiveChain runs a two-task dependent chain (`first` -> `second`) using the
// real Claude Code harness and a scratch remote + local PR server.
//
// Prerequisites when opting in (SPINDLE_LIVE_CLAUDE=1):
//   - SPINDLE_LIVE_CLAUDE_TRUSTED_PARENT: a trusted parent directory under
//     which scratch checkouts inherit Claude Code folder trust.
//   - `spindle` built from this branch must be installed on $PATH and wired
//     into the Claude Code plugin hooks, because hooks/run-hook and agent shell
//     commands (`spindle task finish`) inside live sessions invoke `spindle`
//     from $PATH rather than the test binary.
//   - SPINDLE_LIVE_CLAUDE_MODEL (optional): model flag passed to claude
//     (defaults to "haiku").
func TestLiveChain(t *testing.T) {
	if os.Getenv(liveClaudeEnv) != "1" {
		t.Skipf("set %s=1 to run live Claude Code chain test", liveClaudeEnv)
	}
	model := cmp.Or(os.Getenv("SPINDLE_LIVE_CLAUDE_MODEL"), "haiku")
	parent := os.Getenv("SPINDLE_LIVE_CLAUDE_TRUSTED_PARENT")
	if parent == "" {
		t.Skip("set SPINDLE_LIVE_CLAUDE_TRUSTED_PARENT to a trusted directory for scratch repos")
	}
	top, err := os.MkdirTemp(parent, "spindle-live-chain-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(top) })

	control := "[profiles.big]\nharness = \"claude-code\"\nmodel = \"" + model + "\"\npermission = \"auto\"\n"
	s := newRepoIn(t, top, ".spindle.toml", control)
	h := claude.New()
	if err := h.Preflight(context.Background(), s.dir); err != nil {
		t.Fatalf("claude preflight failed in %s: %v", s.dir, err)
	}
	// LIFO cleanup: stop any still-running background Claude sessions in the
	// task worktrees before os.RemoveAll(top) runs, so timeouts never leak
	// live sessions.
	t.Cleanup(func() {
		stopLiveSessions(t, h, s.worktree("first"), s.worktree("second"))
	})

	// Use the local fake PR server while keeping the real claude-code harness.
	l := dispatch.DefaultLimits()
	l.Pass, l.Server, l.Poll = time.Second, 5*time.Second, 3*time.Second
	s.fakes.Limits = l
	data, err := json.Marshal(s.fakes)
	if err != nil {
		t.Fatal(err)
	}
	s.file = filepath.Join(top, "fakes.json")
	put(t, s.file, string(data))
	s.env = append(s.env, fakesEnv+"="+s.file)

	firstDir := writeLiveTask(t, s, "first", nil, "first.txt",
		"first.txt contains hello from first",
		`# Create first.txt

Create the file `+"`first.txt`"+` in the repository root containing the exact single line:

    hello from first

Then:
1. Stage and commit `+"`first.txt`"+` on the current git branch.
2. Write `+"`.spindle/report.toml`"+` with non-empty `+"`summary`"+`, `+"`interface`"+` (`+"`first.txt`"+`), `+"`not_done`"+` (`+"`None`"+`), and one `+"`[[evidence]]`"+` entry whose `+"`rule`"+` is `+"`first.txt contains hello from first`"+`.
3. Run `+"`spindle task finish --report .spindle/report.toml`"+`.
`)
	secondDir := writeLiveTask(t, s, "second", []string{"first"}, "second.txt",
		"second.txt copies first.txt and adds hello from second",
		`# Create second.txt

Read `+"`first.txt`"+` in the repository root, then create `+"`second.txt`"+` containing the contents of `+"`first.txt`"+` followed by a second line:

    hello from second

Then:
1. Stage and commit `+"`second.txt`"+` on the current git branch.
2. Write `+"`.spindle/report.toml`"+` with non-empty `+"`summary`"+`, `+"`interface`"+` (`+"`second.txt`"+`), `+"`not_done`"+` (`+"`None`"+`), and one `+"`[[evidence]]`"+` entry whose `+"`rule`"+` is `+"`second.txt copies first.txt and adds hello from second`"+`.
3. Run `+"`spindle task finish --report .spindle/report.toml`"+`.
`)

	s.spindle("task", "add", "--allow-serial", firstDir, secondDir)
	v := s.serve()
	waitLiveMerge(t, s, "first", 5*time.Minute)
	waitLiveMerge(t, s, "second", 5*time.Minute)
	v.says("second: is cleaned up")
	if code := v.interrupt(); code != 0 {
		t.Errorf("serve ended with %d", code)
	}
	testutil.RunGit(t, s.dir, "fetch", "-q")
	for _, id := range []string{"first", "second"} {
		if out := s.spindle("status", id); !strings.Contains(out, id+" was closed as done on ") {
			t.Errorf("status %s:\n%s", id, out)
		}
	}
}

func writeLiveTask(t *testing.T, s *site, id string, needs []string, touch, rule, spec string) string {
	t.Helper()
	quoted := make([]string, len(needs))
	for i, n := range needs {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	dir := filepath.Join(".spindle", "drafts", id)
	put(t, filepath.Join(s.dir, dir, "task.toml"), fmt.Sprintf(
		"title = %q\nneeds = [%s]\ntouches = [%q]\n\n[[accept]]\nrule = %q\ncheck = \"true\"\ndeliverable = true\n",
		"Create "+touch, strings.Join(quoted, ", "), touch, rule))
	if !strings.Contains(strings.ToLower(spec), "## decisions") {
		spec = strings.TrimRight(spec, "\n") + "\n\n## Decisions\n\n- Default.\n"
	}
	put(t, filepath.Join(s.dir, dir, "spec.md"), spec)
	return dir
}

func stopLiveSessions(t *testing.T, h session.Harness, dirs ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, dir := range dirs {
		refs, err := h.Find(ctx, dir)
		if err != nil {
			t.Logf("cleanup Find(%s): %v", dir, err)
			continue
		}
		for _, r := range refs {
			if err := h.Stop(ctx, r); err != nil {
				t.Logf("cleanup Stop(%s): %v", r.ID, err)
			}
		}
	}
}

func waitLiveMerge(t *testing.T, s *site, id string, limit time.Duration) {
	t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(time.Second) {
		pulls, err := s.fakes.Server.Pulls()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pulls {
			if p.Branch == trunk.CandidateBranch(id) && p.State == landtest.Open {
				if err := s.fakes.Server.Merge(p.URL); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
	}
	t.Fatalf("timed out after %s waiting for pull request of %s", limit, id)
}

// newRepoIn initializes a scratch repository with a local bare remote under top.
func newRepoIn(t *testing.T, top string, files ...string) *site {
	t.Helper()
	remote, seed := filepath.Join(top, "remote.git"), filepath.Join(top, "seed")
	s := &site{t: t, dir: filepath.Join(top, "repo")}
	s.fakes.Server.Dir = filepath.Join(top, "pulls")
	s.fakes.Server.Repo = remote
	s.env = []string{asSpindleEnv + "=1"}
	testutil.RunGit(t, top, "init", "-q", "--bare", "-b", "main", remote)
	testutil.RunGit(t, top, "init", "-q", "-b", "main", seed)
	for i := 0; i < len(files); i += 2 {
		put(t, filepath.Join(seed, files[i]), files[i+1])
	}
	put(t, filepath.Join(seed, "app.txt"), "one\n")
	testutil.RunGit(t, seed, "add", "-A")
	testutil.RunGit(t, seed, "commit", "-q", "-m", "init")
	testutil.RunGit(t, seed, "push", "-q", remote, "main")
	testutil.RunGit(t, top, "clone", "-q", remote, s.dir)
	if err := os.Mkdir(s.fakes.Server.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}
