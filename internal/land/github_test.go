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
	const rows = `[{"headRefOid":"c1","isCrossRepository":false,"url":"https://github.com/o/r/pull/1"},` +
		`{"headRefOid":"c2","isCrossRepository":true,"url":"https://github.com/o/r/pull/2"}]`
	g, args, _ := fakeGH(t, "echo '"+rows+"'")
	got, err := g.List(context.Background(), "spindle-ready/a")
	if err != nil || len(got) != 1 || got[0] != (PullRequest{Commit: "c1", URL: "https://github.com/o/r/pull/1"}) {
		t.Errorf("list = %+v, %v; want the one that is not from a fork", got, err)
	}
	if !strings.HasPrefix(args(), "pr\nlist\n--repo\ngithub.com/o/r\n--state\nopen\n") || !strings.HasSuffix(args(), "--head\nspindle-ready/a\n") {
		t.Errorf("args = %q", args())
	}
}

func TestGitHubOpenAndClose(t *testing.T) {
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

	pr.Title, pr.Body = strings.Repeat("ü", 300), strings.Repeat("é", 70000)
	if _, err := g.Open(ctx, pr); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(input())); n != maxBody || !strings.HasSuffix(input(), "has the whole text)") {
		t.Errorf("body has %d characters, want %d with a note", n, maxBody)
	}
	if !strings.Contains(args(), "\n"+strings.Repeat("ü", 253)+"...\n") {
		t.Error("the title was not cut to 256 characters")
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
		{"opened by an earlier try", "echo 'a pull request for branch \"x\" into branch \"main\" already exists:' >&2; exit 1", true},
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
	t.Run("gh is missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		var refused *trunk.RefusedError
		if err := (GitHub{Dir: t.TempDir()}).Close(context.Background(), "u"); !errors.As(err, &refused) || !strings.Contains(err.Error(), "https://cli.github.com") {
			t.Errorf("err = %v, want how to install gh", err)
		}
	})
}
