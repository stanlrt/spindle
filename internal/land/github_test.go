package land

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

// fakeGH puts a script in place of gh. It keeps its arguments and its input,
// then runs the given lines. No test talks to a real server.
func fakeGH(t *testing.T, script string) (g GitHub, args, input func() string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script in place of gh")
	}
	dir := t.TempDir()
	text := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + dir + "/args\ncat > " + dir + "/input\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	read := func(name string) func() string {
		return func() string {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
	}
	return GitHub{Dir: t.TempDir(), Repo: "github.com/o/r"}, read("args"), read("input")
}

func TestGitHubList(t *testing.T) {
	const rows = `[{"headRefOid":"c1","isCrossRepository":false,"url":"https://github.com/o/r/pull/1","title":"T","body":"B"},` +
		`{"headRefOid":"c2","isCrossRepository":true,"url":"https://github.com/o/r/pull/2"}]`
	g, args, _ := fakeGH(t, "echo '"+rows+"'")
	got, err := g.List(context.Background(), "spindle-ready/a")
	if err != nil || len(got) != 1 || got[0] != (PullRequest{Commit: "c1", URL: "https://github.com/o/r/pull/1", Title: "T", Body: "B"}) {
		t.Errorf("list = %+v, %v; want the one that is not from a fork", got, err)
	}
	if !strings.HasPrefix(args(), "pr\nlist\n--repo\ngithub.com/o/r\n--state\nopen\n") || !strings.HasSuffix(args(), "--head\nspindle-ready/a\n") {
		t.Errorf("args = %q", args())
	}
}

func TestGitHubListMany(t *testing.T) {
	const resp = `{"data":{"repository":{` +
		`"p0":{"nodes":[{"headRefOid":"c1","isCrossRepository":false,"url":"https://github.com/o/r/pull/1","title":"T1","body":"B1"},{"headRefOid":"cf","isCrossRepository":true,"url":"https://github.com/o/r/pull/9"}]},` +
		`"p1":{"nodes":[{"headRefOid":"c2","isCrossRepository":false,"url":"https://github.com/o/r/pull/2","title":"T2","body":"B2"}]}` +
		`}}}`
	g, args, _ := fakeGH(t, "echo '"+resp+"'")
	got, err := g.ListMany(context.Background(), []string{"spindle-ready/b", "spindle-ready/a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got["spindle-ready/a"]) != 1 || got["spindle-ready/a"][0].URL != "https://github.com/o/r/pull/1" {
		t.Errorf("a = %+v", got["spindle-ready/a"])
	}
	if len(got["spindle-ready/b"]) != 1 || got["spindle-ready/b"][0].URL != "https://github.com/o/r/pull/2" {
		t.Errorf("b = %+v", got["spindle-ready/b"])
	}
	if !strings.Contains(args(), "api\ngraphql\n") || !strings.Contains(args(), "b0=spindle-ready/a\n") || !strings.Contains(args(), "b1=spindle-ready/b\n") {
		t.Errorf("args = %q", args())
	}
}

func TestGitHubOpenEditAndClose(t *testing.T) {
	ctx := context.Background()
	g, args, input := fakeGH(t, "echo; echo https://github.com/o/r/pull/3")
	pr := NewPullRequest{Branch: "spindle-ready/a", Base: "main", Title: "--web `x`", Body: "Body\n$(x)"}
	url, err := g.Open(ctx, pr)
	if err != nil || url != "https://github.com/o/r/pull/3" {
		t.Errorf("url = %q, %v", url, err)
	}
	if want := "pr\ncreate\n--repo\ngithub.com/o/r\n--base\nmain\n--head\nspindle-ready/a\n--title\n--web `x`\n--body-file\n-\n"; args() != want || input() != pr.Body {
		t.Errorf("args = %q with input %q, want %q", args(), input(), want)
	}
	if err := g.Close(ctx, url); err != nil || args() != "pr\nclose\n--repo\ngithub.com/o/r\nhttps://github.com/o/r/pull/3\n" {
		t.Errorf("args = %q, %v", args(), err)
	}

	g, args, input = fakeGH(t, `echo '{"state":"open"}'`)
	if open, err := g.Edit(ctx, url, "--T", "B\n"); err != nil || !open || input() != `{"body":"B\n","title":"--T"}` ||
		args() != "api\nrepos/o/r/pulls/3\n--hostname\ngithub.com\n--method\nPATCH\n--input\n-\n" {
		t.Errorf("args = %q with input %q, open: %v, %v", args(), input(), open, err)
	}
	g, _, _ = fakeGH(t, `echo '{"state":"closed"}'`)
	if open, err := g.Edit(ctx, url, "T", "B"); err != nil || open {
		t.Errorf("open: %v, %v; want a closed one", open, err)
	}
	g, _, _ = fakeGH(t, "echo '{}'")
	if _, err := g.Edit(ctx, url, "T", "B"); err == nil {
		t.Error("an answer without a state counts as an answer")
	}

	g, _, _ = fakeGH(t, "echo nothing")
	if _, err := g.Open(ctx, pr); err == nil {
		t.Error("an answer without an address counts as opened")
	}
}

// TestNewGitHub names the repository of trunk, whatever other remotes there are.
func TestNewGitHub(t *testing.T) {
	ctx := context.Background()
	s := newClone(t)
	testutil.RunGit(t, s.Dir(), "remote", "add", "upstream", "https://github.com/up-owner/proj.git")
	_, args, _ := fakeGH(t, "echo '[]'")
	// ssh knows one more name for GitHub and one for another server.
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$3\" in github-work) echo 'user git'; echo 'hostname ssh.github.com';; *) echo \"hostname $3\";; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for address, want := range map[string]string{
		"https://github.com/fork-owner/proj.git":         "github.com/fork-owner/proj",
		"https://someone@www.GitHub.com/fork-owner/a.b/": "github.com/fork-owner/a.b",
		"git@github.com:fork-owner/proj.git":             "github.com/fork-owner/proj",
		"github.com:/fork-owner/proj":                    "github.com/fork-owner/proj",
		"ssh://git@ssh.github.com:443/fork-owner/proj":   "github.com/fork-owner/proj",
		"git@github-work:fork-owner/proj.git":            "github.com/fork-owner/proj",
		"https://gitlab.com/o/r.git":                     "",
		"https://github-work/o/r.git":                    "", // a name for ssh only
		"git@gitlab.com:o/r.git":                         "",
		"https://github.com/o":                           "",
		"https://github.com/o/group/r":                   "",
		"https://github.com.evil.example/o/r":            "",
		"/srv/git/o/r.git":                               "",
		"file:///srv/r.git":                              "",
		"../o/r":                                         "",
	} {
		testutil.RunGit(t, s.Dir(), "remote", "set-url", "origin", address)
		g, err := NewGitHub(ctx, s)
		if want == "" {
			var setup *trunk.SetupError
			if !errors.As(err, &setup) || !strings.Contains(err.Error(), "git remote set-url origin") {
				t.Errorf("%s: %+v, %v; want a SetupError", address, g, err)
			}
			continue
		}
		if err != nil || g != (GitHub{Dir: s.Dir(), Repo: want}) {
			t.Errorf("%s: %+v, %v; want %s", address, g, err, want)
			continue
		}
		if _, err := g.List(ctx, "x"); err != nil || !strings.HasPrefix(args(), "pr\nlist\n--repo\n"+want+"\n") {
			t.Errorf("%s: args = %q, %v; want the repository %s", address, args(), err, want)
		}
	}
}

// newClone returns the trunk of a clone.
func newClone(t *testing.T) *trunk.Trunk {
	t.Helper()
	testutil.GitEnv(t)
	seed, dir := t.TempDir(), filepath.Join(t.TempDir(), "clone")
	testutil.RunGit(t, seed, "init", "-q", "-b", "main")
	testutil.RunGit(t, seed, "commit", "-q", "--allow-empty", "-m", "init")
	testutil.RunGit(t, seed, "clone", "-q", seed, dir)
	repo, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := trunk.Open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestGitHubErrors(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		refused      bool
	}{
		{"no network", "echo 'error connecting to api.github.com' >&2; exit 1", false},
		{"server fault", "echo 'HTTP 502: Bad Gateway' >&2; exit 1", false},
		{"rate limit", "echo 'HTTP 403: API rate limit exceeded' >&2; exit 1", false},
		{"passing fault", "echo 'GraphQL: Something went wrong while executing your query' >&2; exit 1", false},
		{"no right", "echo 'HTTP 403: Resource not accessible' >&2; exit 1", true},
		{"bad request", "echo 'pull request create failed: GraphQL: No commits between main and x' >&2; exit 1", true},
		{"other bad request", "echo 'gh: Validation Failed (HTTP 422)' >&2; exit 1", true},
		{"task with a telling name", "echo 'GraphQL: No commits between main and spindle-ready/timeout' >&2; exit 1", true},
		// The server lags behind.
		{"opened by an earlier try", "echo 'a pull request for branch \"x\" into branch \"main\" already exists:' >&2; exit 1", false},
		{"opened meanwhile", "echo 'GraphQL: A pull request already exists for o:x. (createPullRequest)' >&2; exit 1", false},
		{"branch just pushed", "echo \"GraphQL: Head sha can't be blank, Base sha can't be blank, No commits between main and x, Head ref must be a branch (createPullRequest)\" >&2; exit 1", false},
		{"no GitHub remote", "echo 'none of the git remotes configured for this repository point to a known GitHub host' >&2; exit 1", true},
		{"not logged in", "exit 4", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, _, _ := fakeGH(t, tc.script)
			err := g.Close(context.Background(), "u")
			var refused *trunk.RefusedError
			if errors.As(err, &refused) != tc.refused || errors.Is(err, trunk.ErrNoAnswer) == tc.refused {
				t.Errorf("err = %v, want refused: %v", err, tc.refused)
			}
		})
	}
	t.Run("merged", func(t *testing.T) {
		g, _, _ := fakeGH(t, "echo \"X Pull request o/r#1 (Fix HTTP 404 and timeout) can't be closed because it was already merged\" >&2; exit 1")
		var refused *trunk.RefusedError
		if err := g.Close(context.Background(), "u"); !errors.Is(err, ErrMerged) || errors.Is(err, trunk.ErrNoAnswer) || errors.As(err, &refused) {
			t.Errorf("err = %v, want ErrMerged", err)
		}
	})
	t.Run("gh is missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		var refused *trunk.RefusedError
		if err := (GitHub{Dir: t.TempDir()}).Close(context.Background(), "u"); !errors.As(err, &refused) || !strings.Contains(err.Error(), "https://cli.github.com") {
			t.Errorf("err = %v, want how to install gh", err)
		}
	})
}

func TestGitHubPRChecks(t *testing.T) {
	ctx := context.Background()

	t.Run("passed", func(t *testing.T) {
		const rows = `[{"name":"build","state":"SUCCESS","bucket":"pass","link":"https://github.com/o/r/runs/1"},` +
			`{"name":"docs","state":"SKIPPED","bucket":"skipping","link":"https://github.com/o/r/runs/2"}]`
		g, args, _ := fakeGH(t, "echo '"+rows+"'")
		got, err := g.PRChecks(ctx, "https://github.com/o/r/pull/42")
		if err != nil {
			t.Fatalf("PRChecks: %v", err)
		}
		if got.State != CheckPassed || got.Total != 2 || len(got.Failed) != 0 {
			t.Errorf("got = %+v, want CheckPassed (total=2)", got)
		}
		wantArgs := "pr\nchecks\n--repo\ngithub.com/o/r\nhttps://github.com/o/r/pull/42\n--json\nname,state,bucket,link\n"
		if args() != wantArgs {
			t.Errorf("args = %q, want %q", args(), wantArgs)
		}
	})

	t.Run("pending with exit code 8", func(t *testing.T) {
		const rows = `[{"name":"build","state":"SUCCESS","bucket":"pass","link":"https://github.com/o/r/runs/1"},` +
			`{"name":"test","state":"IN_PROGRESS","bucket":"pending","link":"https://github.com/o/r/runs/2"}]`
		g, _, _ := fakeGH(t, "echo '"+rows+"'; exit 8")
		got, err := g.PRChecks(ctx, "42")
		if err != nil {
			t.Fatalf("PRChecks pending: %v", err)
		}
		if got.State != CheckPending || got.NoChecks || got.Total != 2 {
			t.Errorf("got = %+v, want CheckPending (NoChecks=false, total=2)", got)
		}
	})

	t.Run("failed with exit code 1", func(t *testing.T) {
		const rows = `[{"name":"build","state":"SUCCESS","bucket":"pass","link":"https://github.com/o/r/runs/1"},` +
			`{"name":"unit","state":"FAILURE","bucket":"fail","link":"https://github.com/o/r/runs/2"},` +
			`{"name":"lint","state":"CANCELLED","bucket":"cancel","link":"https://github.com/o/r/runs/3"}]`
		g, _, _ := fakeGH(t, "echo '"+rows+"'; exit 1")
		got, err := g.PRChecks(ctx, "42")
		if err != nil {
			t.Fatalf("PRChecks failed: %v", err)
		}
		if got.State != CheckFailed || len(got.Failed) != 2 {
			t.Fatalf("got = %+v, want CheckFailed with 2 failures", got)
		}
		if got.Failed[0] != (FailedCheck{Name: "unit", Conclusion: "failure", URL: "https://github.com/o/r/runs/2"}) {
			t.Errorf("Failed[0] = %+v", got.Failed[0])
		}
		if got.Failed[1] != (FailedCheck{Name: "lint", Conclusion: "cancelled", URL: "https://github.com/o/r/runs/3"}) {
			t.Errorf("Failed[1] = %+v", got.Failed[1])
		}
	})

	t.Run("no checks reported", func(t *testing.T) {
		g, _, _ := fakeGH(t, "echo \"no checks reported on the 'spindle-ready/a' branch\" >&2; exit 1")
		got, err := g.PRChecks(ctx, "42")
		if err != nil {
			t.Fatalf("PRChecks no checks: %v", err)
		}
		if got.State != CheckPending || !got.NoChecks {
			t.Errorf("got = %+v, want CheckPending with NoChecks=true", got)
		}
	})
}

func TestGitHubCommitChecks(t *testing.T) {
	ctx := context.Background()

	t.Run("passed", func(t *testing.T) {
		const resp = `{"total_count":2,"check_runs":[` +
			`{"name":"ci","status":"completed","conclusion":"success","html_url":"https://github.com/o/r/runs/10"},` +
			`{"name":"optional","status":"completed","conclusion":"neutral","html_url":"https://github.com/o/r/runs/11"}]}`
		g, args, _ := fakeGH(t, "echo '"+resp+"'")
		got, err := g.CommitChecks(ctx, "deadbeef")
		if err != nil {
			t.Fatalf("CommitChecks: %v", err)
		}
		if got.State != CheckPassed || got.Total != 2 {
			t.Errorf("got = %+v, want CheckPassed (total=2)", got)
		}
		wantArgs := "api\nrepos/o/r/commits/deadbeef/check-runs\n--hostname\ngithub.com\n"
		if args() != wantArgs {
			t.Errorf("args = %q, want %q", args(), wantArgs)
		}
	})

	t.Run("pending", func(t *testing.T) {
		const resp = `{"total_count":2,"check_runs":[` +
			`{"name":"ci","status":"completed","conclusion":"success","html_url":"https://github.com/o/r/runs/10"},` +
			`{"name":"deploy","status":"in_progress","conclusion":null,"html_url":"https://github.com/o/r/runs/11"}]}`
		g, _, _ := fakeGH(t, "echo '"+resp+"'")
		got, err := g.CommitChecks(ctx, "deadbeef")
		if err != nil {
			t.Fatalf("CommitChecks pending: %v", err)
		}
		if got.State != CheckPending || got.NoChecks || got.Total != 2 {
			t.Errorf("got = %+v, want CheckPending (NoChecks=false, total=2)", got)
		}
	})

	t.Run("failed", func(t *testing.T) {
		const resp = `{"total_count":1,"check_runs":[` +
			`{"name":"main-ci","status":"completed","conclusion":"failure","html_url":"https://github.com/o/r/runs/99"}]}`
		g, _, _ := fakeGH(t, "echo '"+resp+"'")
		got, err := g.CommitChecks(ctx, "deadbeef")
		if err != nil {
			t.Fatalf("CommitChecks failed: %v", err)
		}
		if got.State != CheckFailed || len(got.Failed) != 1 {
			t.Fatalf("got = %+v, want CheckFailed with 1 failure", got)
		}
		if got.Failed[0] != (FailedCheck{Name: "main-ci", Conclusion: "failure", URL: "https://github.com/o/r/runs/99"}) {
			t.Errorf("Failed[0] = %+v", got.Failed[0])
		}
	})

	t.Run("empty check runs", func(t *testing.T) {
		const resp = `{"total_count":0,"check_runs":[]}`
		g, _, _ := fakeGH(t, "echo '"+resp+"'")
		got, err := g.CommitChecks(ctx, "deadbeef")
		if err != nil {
			t.Fatalf("CommitChecks empty: %v", err)
		}
		if got.State != CheckPending || !got.NoChecks {
			t.Errorf("got = %+v, want CheckPending with NoChecks=true", got)
		}
	})
}
