package trunk

import (
	"context"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/testutil"
)

// http lets the clones reach the server over HTTP. For a request for which deny
// gives a status, that is the whole answer.
func (s *server) http(deny func(*http.Request) int) *httptest.Server {
	s.t.Helper()
	backend := filepath.Join(testutil.RunGit(s.t, s.dir, "--exec-path"), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		s.t.Skip(err)
	}
	s.git("config", "http.receivepack", "true")
	h := &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + s.dir, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := deny(r); status != 0 {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(status)
			return
		}
		h.ServeHTTP(w, r)
	}))
	s.t.Cleanup(srv.Close)
	return srv
}

// prePush gives the clone a pre-push hook.
func (c *clone) prePush(script string) {
	c.t.Helper()
	if runtime.GOOS == "windows" {
		c.t.Skip("needs a shell script as a hook")
	}
	if err := os.WriteFile(filepath.Join(c.dir, ".git", "hooks", "pre-push"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		c.t.Fatal(err)
	}
}

// commitA tries to add task a.
func (c *clone) commitA() error {
	_, err := c.Commit(context.Background(), func(State) (Change, error) { return Add("docs: add", draft("a")), nil })
	return err
}

// TestHTTPAnswers has a server that answers without git. A denial is an answer;
// a fault is none. The hook lets every push pass, so it is never to blame.
func TestHTTPAnswers(t *testing.T) {
	isPush := func(r *http.Request) bool { return strings.Contains(r.URL.String(), "git-receive-pack") }
	for _, tc := range []struct {
		name    string
		status  int
		when    func(*http.Request) bool
		refused string
	}{
		{"reading is denied", 403, func(*http.Request) bool { return true }, "error: 403"},
		{"nobody is logged in", 401, func(*http.Request) bool { return true }, "terminal prompts disabled"},
		{"no such repository", 404, func(*http.Request) bool { return true }, "not found"},
		{"pushing is denied", 403, isPush, "error: 403"},
		{"the pack is denied", 403, func(r *http.Request) bool { return isPush(r) && r.Method == http.MethodPost }, "HTTP 403"},
		{"server fault", 502, func(*http.Request) bool { return true }, ""},
		{"server fault on a push", 502, isPush, ""},
		{"server fault on the pack", 502, func(r *http.Request) bool { return isPush(r) && r.Method == http.MethodPost }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t)
			t.Setenv("GIT_ASKPASS", "") // no window of an editor either
			c := s.clone()
			c.prePush("exit 0")
			srv := s.http(func(r *http.Request) int {
				if tc.when(r) {
					return tc.status
				}
				return 0
			})
			c.git("remote", "set-url", "origin", srv.URL)
			err := c.commitA()
			var refused *RefusedError
			if errors.As(err, &refused) != (tc.refused != "") || errors.Is(err, ErrNoAnswer) != (tc.refused == "") {
				t.Fatalf("err = %v, want refused: %v", err, tc.refused != "")
			}
			if refused != nil && (!strings.Contains(refused.Reason, tc.refused) || refused.Branch != "") {
				t.Errorf("err = %+v, want the reason %q and no branch", refused, tc.refused)
			}
			// A server may still take the commit on another branch.
			if strings.HasPrefix(tc.name, "push") && refused != nil && !strings.Contains(err.Error(), "the branch for a pull request failed too") {
				t.Errorf("err = %v, want a try with another branch", err)
			}
		})
	}
}

func TestExplain(t *testing.T) {
	for words, refused := range map[string]bool{
		"git@example.com: Permission denied (publickey). fatal: Could not read from remote repository.":                true,
		"ERROR: Permission to o/r.git denied to someone. fatal: Could not read from remote repository.":                true,
		"ERROR: Repository not found. fatal: Could not read from remote repository.":                                   true,
		"Host key verification failed. fatal: Could not read from remote repository.":                                  true,
		"remote: Invalid username or token. fatal: Authentication failed for 'https://example.com/o/r/'":               true,
		"ssh: connect to host example.com port 22: Connection timed out fatal: Could not read from remote repository.": false,
		"fatal: unable to access 'https://example.com/o/r/': Could not resolve host: example.com":                      false,
		"send-pack: unexpected disconnect while reading sideband packet fatal: the remote end hung up unexpectedly":    false,
		"fatal: unable to access 'https://example.com/o/r/': The requested URL returned error: 429":                    false,
		"error: cannot open '.git/objects/x': Permission denied":                                                       false,
	} {
		err := explain(context.Background(), errors.New("git fetch origin: exit status 128: "+words))
		var r *RefusedError
		if errors.As(err, &r) != refused || errors.Is(err, ErrNoAnswer) == refused {
			t.Errorf("%q: err = %v, want refused: %v", words, err, refused)
		}
		if refused && r.Reason != words {
			t.Errorf("reason = %q, want %q", r.Reason, words)
		}
	}
}

// TestServerReportsNothing has a server that took the push but did not say what
// became of the ref. No retry may hide that the change can be on trunk.
func TestServerReportsNothing(t *testing.T) {
	for name, script := range map[string]string{
		"a failure for the ref": `printf '!\tx:refs/heads/release/2\t[remote failure] (remote failed to report status)\n'`,
		"no word, and no hook":  ":",
	} {
		t.Run(name, func(t *testing.T) {
			c := newServer(t).clone()
			wrapGit(t, `case " $* " in *" push "*) `+script+`; echo 'error: failed to push some refs' >&2; exit 1;; esac`)
			if err := c.commitA(); !errors.Is(err, ErrNoAnswer) {
				t.Errorf("err = %v, want ErrNoAnswer", err)
			}
		})
	}
	// Success alone is no word about the ref either.
	c := newServer(t).clone()
	wrapGit(t, `case " $* " in *" push "*) echo Done; exit 0;; esac`)
	if err := c.commitA(); err == nil || !strings.Contains(err.Error(), "without a word about refs/heads/release/2") {
		t.Errorf("err = %v, want one about the missing word", err)
	}
}

func TestStoppedByHook(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	before := s.tip()
	const failure = "echo 'the tests failed with HTTP 403'"
	for output, tc := range map[string]struct{ script, want string }{
		"stderr":      {failure + " >&2; exit 1", "the tests failed with HTTP 403 "},
		"stdout":      {failure + "; exit 1", "the tests failed with HTTP 403 "},
		"long stdout": {"printf '%05000d ' 0; " + failure + "; exit 1", "...000"},
	} {
		c.prePush(tc.script)
		for name, err := range map[string]error{
			"commit": c.commitA(),
			"branch": c.PushBranch(context.Background(), CandidateBranch("a"), before),
		} {
			var hook *HookError
			if !errors.As(err, &hook) || errors.Is(err, ErrNoAnswer) ||
				!strings.HasPrefix(err.Error(), "the pre-push hook of this repository stopped the push: "+tc.want) ||
				strings.Count(err.Error(), "the tests failed with HTTP 403") != 1 || len(err.Error()) > 2*maxHookOutput {
				t.Errorf("%s, %s: err = %v, want the words of the hook", output, name, err)
			}
		}
	}
	if s.tip() != before {
		t.Error("trunk moved")
	}
}

// TestPushIgnoresSettings has settings of the user that change what git push
// does. Trunk and the branch must still arrive, and nothing else.
func TestPushIgnoresSettings(t *testing.T) {
	for _, setting := range [][2]string{
		{"push.recurseSubmodules", "only"},
		{"push.followTags", "true"},
		{"remote.origin.mirror", "true"},
		{"url.OTHER.pushInsteadOf", "SERVER"}, // another way to the same server
	} {
		t.Run(setting[0], func(t *testing.T) {
			s := newServer(t)
			other := filepath.Join(t.TempDir(), "other")
			if err := os.Symlink(s.dir, other); err != nil {
				t.Skip(err)
			}
			c := s.clone()
			c.git("tag", "-a", "-m", "mine", "mine")
			c.git("config", strings.Replace(setting[0], "OTHER", other, 1), strings.Replace(setting[1], "SERVER", s.dir, 1))
			commit := c.add(draft("a"))
			branch := CandidateBranch("a")
			if err := c.PushBranch(context.Background(), branch, commit); err != nil {
				t.Fatal(err)
			}
			want := "refs/heads/release/2 " + commit + "\nrefs/heads/" + branch + " " + commit
			if got := s.git("for-each-ref", "--format=%(refname) %(objectname)"); got != want {
				t.Errorf("the server has\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// TestPushGoesElsewhere fetches from one server and pushes to another one, as
// a person does who works with a fork.
func TestPushGoesElsewhere(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	before := s.tip()
	fork := filepath.Join(t.TempDir(), "fork.git")
	testutil.RunGit(t, s.dir, "clone", "-q", "--bare", s.dir, fork)
	c.git("config", "remote.origin.pushurl", fork)
	check := func(what string, err error) {
		t.Helper()
		var setup *SetupError
		if !errors.As(err, &setup) || !strings.Contains(err.Error(), "remote.origin.pushurl") {
			t.Errorf("%s: err = %v, want a SetupError about pushurl", what, err)
		}
	}
	check("the first commit", c.commitA())
	check("a commit after the fork moved", func() error {
		_, err := c.Commit(context.Background(), func(State) (Change, error) { return Add("other", draft("b")), nil })
		return err
	}())
	for _, commit := range []string{before, c.builder("x", map[string]string{"x": "1"})} {
		check("a branch", c.PushBranch(context.Background(), CandidateBranch("a"), commit))
	}
	if s.git("for-each-ref", "--format=%(refname) %(objectname)") != "refs/heads/release/2 "+before {
		t.Error("the server changed")
	}
}

// TestServerWordsInEnglish checks the environment, because the languages of git
// are seldom installed.
func TestServerWordsInEnglish(t *testing.T) {
	s := newServer(t)
	c := s.clone()
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("GIT_LOG", log)
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	wrapGit(t, `for a in "$@"; do case "$a" in fetch|push|ls-remote|merge-tree|update-index) echo "$a $LC_ALL" >> "$GIT_LOG"; break;; esac; done`)
	commit := c.add(draft("a"))
	if err := c.PushBranch(context.Background(), CandidateBranch("a"), commit); err != nil {
		t.Fatal(err)
	}
	c.merge(commit)
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range lines(string(data)) {
		if !strings.HasSuffix(line, " C") {
			t.Errorf("git speaks another language: %s", line)
		}
	}
	for _, command := range []string{"fetch", "push", "ls-remote", "merge-tree", "update-index"} {
		if !strings.Contains(string(data), command+" C\n") {
			t.Errorf("%s did not run", command)
		}
	}
}

// lock holds a ref of the server for some time, as another push does.
func (s *server) lock(ref string, d time.Duration) {
	s.t.Helper()
	name := filepath.Join(s.dir, "refs", "heads", filepath.FromSlash(ref)+".lock")
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(name, nil, 0o644); err != nil {
		s.t.Fatal(err)
	}
	if d > 0 {
		done := make(chan struct{})
		time.AfterFunc(d, func() { os.Remove(name); close(done) })
		s.t.Cleanup(func() { <-done })
	}
}

// TestLockedOnServer has another push that holds the ref for a moment.
func TestLockedOnServer(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	s.lock("release/2", 300*time.Millisecond)
	commit := c.add(draft("a"))
	if s.tip() != commit {
		t.Errorf("trunk = %s, want %s", s.tip(), commit)
	}
	branch := CandidateBranch("a")
	s.lock(branch, 300*time.Millisecond)
	if err := c.PushBranch(ctx, branch, commit); err != nil || s.git("rev-parse", branch) != commit {
		t.Errorf("err = %v, want the branch", err)
	}
	if got := s.git("branch", "--list", fallbackPrefix+"*"); got != "" {
		t.Errorf("left on the server: %s", got)
	}

	// A lock that stays is a refusal in the end.
	s.lock("release/2", 0)
	var refused *RefusedError
	if _, err := c.Commit(ctx, func(State) (Change, error) { return Add("docs: add", draft("b")), nil }); !errors.As(err, &refused) || refused.Branch == "" {
		t.Errorf("err = %v, want a refusal with a branch", err)
	}
}
