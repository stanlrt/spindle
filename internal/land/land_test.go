package land_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

// site is a clone, its remote and the pull requests of that remote.
type site struct {
	t      *testing.T
	dir    string
	trunk  *trunk.Trunk
	server landtest.Server
	land.PullRequests
}

func newSite(t *testing.T, tasks ...string) *site {
	t.Helper()
	testutil.GitEnv(t)
	remote, dir := filepath.Join(t.TempDir(), "remote.git"), filepath.Join(t.TempDir(), "clone")
	testutil.RunGit(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", remote)
	seed := t.TempDir()
	testutil.RunGit(t, seed, "init", "-q", "-b", "main")
	testutil.RunGit(t, seed, "commit", "-q", "--allow-empty", "-m", "init")
	testutil.RunGit(t, seed, "push", "-q", remote, "main")
	testutil.RunGit(t, seed, "clone", "-q", remote, dir)
	repo, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := trunk.Open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	server := landtest.Server{Dir: t.TempDir(), Repo: remote}
	s := &site{t: t, dir: dir, trunk: tr, server: server, PullRequests: land.PullRequests{Trunk: tr, Server: server}}
	var drafts []trunk.Draft
	for _, id := range tasks {
		drafts = append(drafts, trunk.Draft{ID: id, Files: []trunk.File{{Path: "docs/spindle/tasks/" + id + "/task.toml", Data: []byte("title = \"T\"\n")}}})
	}
	if len(drafts) > 0 {
		if _, err := tr.Commit(context.Background(), func(trunk.State) (trunk.Change, error) { return trunk.Add("add", drafts...), nil }); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *site) state() trunk.State {
	s.t.Helper()
	ctx := context.Background()
	if err := s.trunk.Fetch(ctx); err != nil {
		s.t.Fatal(err)
	}
	tips, err := s.trunk.Tips(ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	state, err := s.trunk.Read(ctx, tips.Trunk)
	if err != nil {
		s.t.Fatal(err)
	}
	return state
}

// candidate is the candidate of a task whose builder wrote one file.
func (s *site) candidate(id, content string) land.Candidate {
	s.t.Helper()
	state := s.state()
	wt := filepath.Join(s.t.TempDir(), "wt")
	testutil.RunGit(s.t, s.dir, "worktree", "add", "-q", "--detach", wt, state.Commit)
	if err := os.WriteFile(filepath.Join(wt, id+".txt"), []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
	testutil.RunGit(s.t, wt, "add", "-A")
	testutil.RunGit(s.t, wt, "commit", "-q", "-m", "work")
	work := testutil.RunGit(s.t, wt, "rev-parse", "HEAD")
	commit, err := s.trunk.Candidate(context.Background(), state, trunk.Claim{ID: id, Commit: work, Date: time.Now(), Message: id})
	if err != nil {
		s.t.Fatal(err)
	}
	return land.Candidate{ID: id, Commit: commit, Title: "Title of " + id, Body: "Body of " + id}
}

func (s *site) publish(c land.Candidate) string {
	s.t.Helper()
	ref, err := s.Publish(context.Background(), c)
	if err != nil {
		s.t.Fatal(err)
	}
	return ref
}

func (s *site) lookup() map[string]land.Published {
	s.t.Helper()
	got, err := s.Lookup(context.Background())
	if err != nil {
		s.t.Fatal(err)
	}
	return got
}

// states returns the states of all pull requests in one line.
func (s *site) states() string {
	s.t.Helper()
	pulls, err := s.server.Pulls()
	if err != nil {
		s.t.Fatal(err)
	}
	var out []string
	for _, p := range pulls {
		out = append(out, string(p.State))
	}
	return strings.Join(out, " ")
}

func TestPublishAndMerge(t *testing.T) {
	s := newSite(t, "a", "b")
	a, b := s.candidate("a", "a\n"), s.candidate("b", "b\n")
	refA, refB := s.publish(a), s.publish(b)
	if again := s.publish(a); again != refA || s.states() != "open open" {
		t.Errorf("published again as %s with %s, want %s", again, s.states(), refA)
	}
	pulls, err := s.server.Pulls()
	if err != nil {
		t.Fatal(err)
	}
	if p := pulls[0]; p.Branch != "spindle-ready/a" || p.Base != "main" || p.Title != "Title of a" || !strings.Contains(p.Body, "\nBody of a\n") {
		t.Errorf("pull request = %+v", p)
	}
	if got := s.lookup(); len(got) != 2 || got["a"] != (land.Published{Commit: a.Commit, Ref: refA}) || got["b"].Ref != refB {
		t.Errorf("published = %+v", got)
	}

	// Both land, and the second one was not built again.
	for _, ref := range []string{refA, refB} {
		if err := s.server.Merge(ref); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.lookup(); len(got) != 0 {
		t.Errorf("published = %+v, want nothing after the merges", got)
	}
	if state := s.state(); len(state.Folders) != 0 || len(state.Closed) != 2 {
		t.Errorf("trunk = %+v, want two closed tasks", state)
	}
}

func TestPublishNewCandidate(t *testing.T) {
	s := newSite(t, "a")
	first, second := s.candidate("a", "1\n"), s.candidate("a", "2\n")
	second.Title, second.Body = "Second title", "Second body"
	ref := s.publish(first)
	if got := s.publish(second); got != ref || s.lookup()["a"].Commit != second.Commit {
		t.Errorf("published as %s with %+v, want %s in %s", got, s.lookup(), second.Commit, ref)
	}
	s.wantText("Second title", "Second body")
}

// wantText checks what the only pull request says. It has one report at a time.
func (s *site) wantText(title, body string) {
	s.t.Helper()
	pulls, err := s.server.Pulls()
	if err != nil {
		s.t.Fatal(err)
	}
	if len(pulls) != 1 || pulls[0].Title != title || !strings.Contains(pulls[0].Body, body) || strings.Contains(pulls[0].Body, "Body of a") {
		s.t.Errorf("pull requests = %+v, want one with %q and %q", pulls, title, body)
	}
}

// TestPublishEndsBeforeEdit ends a Publish between the push and the edit. Lookup
// then shows the new commit, although the text is old. So Publish must be called
// again, and that puts it right.
func TestPublishEndsBeforeEdit(t *testing.T) {
	s := newSite(t, "a")
	first, second := s.candidate("a", "1\n"), s.candidate("a", "2\n")
	second.Title, second.Body = "Second title", "Second body"
	s.publish(first)
	s.Server = noEdit{s.server}
	if _, err := s.Publish(context.Background(), second); !errors.Is(err, trunk.ErrNoAnswer) {
		t.Fatalf("err = %v, want ErrNoAnswer", err)
	}
	s.Server = s.server
	if got := s.lookup()["a"].Commit; got != second.Commit {
		t.Errorf("published = %s, want %s", got, second.Commit)
	}
	s.publish(second)
	s.wantText("Second title", "Second body")
}

// TestPublishAfterLateClosure has a pull request that a person just closed and
// that the server still lists. Also the same candidate needs a new one.
func TestPublishAfterLateClosure(t *testing.T) {
	s := newSite(t, "a")
	c := s.candidate("a", "a\n")
	ref := s.publish(c)
	if err := s.server.CloseLate(ref); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := s.publish(c); got == ref || s.states() != "closed open" || s.lookup()["a"].Ref != got {
			t.Errorf("published as %s with %s, want a new pull request", got, s.states())
		}
	}
}

// TestPublishWithoutRoom has a person whose text fills the pull request.
func TestPublishWithoutRoom(t *testing.T) {
	s := newSite(t, "a")
	first, second := s.candidate("a", "1\n"), s.candidate("a", "2\n")
	ref := s.publish(first)
	note := strings.Repeat("x", 65536)
	if _, err := s.server.Edit(context.Background(), ref, "Mine", note); err != nil {
		t.Fatal(err)
	}
	if got := s.publish(second); got != ref {
		t.Errorf("published as %s, want %s", got, ref)
	}
	s.wantText("Mine", note)
}

type noEdit struct{ landtest.Server }

func (noEdit) Edit(context.Context, string, string, string) (bool, error) {
	return false, trunk.ErrNoAnswer
}

// TestPublishBeforeListed has a server that does not list a new pull request
// yet. That passes, so nobody must act.
func TestPublishBeforeListed(t *testing.T) {
	s := newSite(t, "a")
	c := s.candidate("a", "a\n")
	ref := s.publish(c)
	s.Server = emptyList{s.server}
	if _, err := s.Publish(context.Background(), c); !errors.Is(err, trunk.ErrNoAnswer) {
		t.Errorf("err = %v, want ErrNoAnswer", err)
	}
	s.Server = s.server
	if got := s.publish(c); got != ref || s.states() != "open" {
		t.Errorf("published as %s with %s, want %s", got, s.states(), ref)
	}
}

type emptyList struct{ landtest.Server }

func (emptyList) List(context.Context, string) ([]land.PullRequest, error) { return nil, nil }

// TestPublishAfterInterruption starts from each point at which a first try can
// have ended.
func TestPublishAfterInterruption(t *testing.T) {
	ctx := context.Background()
	t.Run("only pushed", func(t *testing.T) {
		s := newSite(t, "a")
		c := s.candidate("a", "a\n")
		if err := s.server.SetDown(true); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Publish(ctx, c); !errors.Is(err, trunk.ErrNoAnswer) {
			t.Fatalf("err = %v, want ErrNoAnswer", err)
		}
		if err := s.server.SetDown(false); err != nil {
			t.Fatal(err)
		}
		if len(s.lookup()) != 0 {
			t.Fatal("published without a server")
		}
		s.publish(c)
		if s.states() != "open" {
			t.Errorf("pull requests = %s, want one", s.states())
		}
	})
	t.Run("the first opening arrives late", func(t *testing.T) {
		s := newSite(t, "a")
		s.Server = lateServer{s.server}
		c := s.candidate("a", "a\n")
		c.Body = "New body"
		s.publish(c)
		s.wantText(c.Title, c.Body)
	})
}

// lateServer opens a pull request, with an older text, just before the caller.
type lateServer struct{ landtest.Server }

func (s lateServer) Open(ctx context.Context, pr land.NewPullRequest) (string, error) {
	old := pr
	old.Body = strings.Replace(pr.Body, "New body", "Body of a", 1)
	if _, err := s.Server.Open(ctx, old); err != nil {
		return "", err
	}
	return s.Server.Open(ctx, pr)
}

// TestForkIsNotOurs checks that a pull request of a stranger, whose branch has
// the name of ours, is never taken for the candidate.
func TestForkIsNotOurs(t *testing.T) {
	s := newSite(t, "a")
	stranger, err := s.server.OpenFork(land.NewPullRequest{Branch: trunk.CandidateBranch("a"), Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.lookup(); len(got) != 0 {
		t.Errorf("published = %+v, want nothing", got)
	}
	if ref := s.publish(s.candidate("a", "a\n")); ref == stranger {
		t.Error("the pull request of a stranger counts as published")
	}
	if err := s.Withdraw(context.Background(), "a"); err != nil || s.states() != "open closed" {
		t.Errorf("pull requests = %s, %v; want only ours closed", s.states(), err)
	}
}

func TestWithdraw(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b")
	c := s.candidate("a", "a\n")
	s.publish(c)
	s.publish(s.candidate("b", "b\n"))
	for range 2 {
		if err := s.Withdraw(ctx, "a"); err != nil || s.states() != "closed open" {
			t.Errorf("pull requests = %s, %v; want only the first closed", s.states(), err)
		}
	}
	// An opening that was on its way cannot succeed any more.
	if _, err := s.server.Open(ctx, land.NewPullRequest{Branch: trunk.CandidateBranch("a"), Base: "main"}); err == nil {
		t.Error("a pull request was opened after the withdrawal")
	}
	s.publish(c)
	if s.states() != "closed open open" {
		t.Errorf("pull requests = %s, want a new one", s.states())
	}
	if err := s.server.SetDown(true); err != nil {
		t.Fatal(err)
	}
	if err := s.Withdraw(ctx, "a"); !errors.Is(err, trunk.ErrNoAnswer) {
		t.Errorf("err = %v, want ErrNoAnswer", err)
	}
}

// TestWithdrawBeforeLateOpening has an interrupted Publish whose request reaches
// the server right after Withdraw looked for pull requests.
func TestWithdrawBeforeLateOpening(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a")
	c := s.candidate("a", "a\n")
	branch := trunk.CandidateBranch("a")
	if err := s.trunk.PushBranch(ctx, branch, c.Commit); err != nil {
		t.Fatal(err)
	}
	late := &lateOpening{Server: s.server, pr: land.NewPullRequest{Branch: branch, Base: "main"}}
	s.Server = late
	if err := s.Withdraw(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if late.err == nil || s.states() != "" {
		t.Errorf("the late request gave %v and the pull requests %q, want none", late.err, s.states())
	}
}

// lateOpening opens a pull request right after the first look.
type lateOpening struct {
	landtest.Server
	pr  land.NewPullRequest
	err error
}

func (s *lateOpening) List(ctx context.Context, branch string) ([]land.PullRequest, error) {
	open, err := s.Server.List(ctx, branch)
	_, s.err = s.Server.Open(ctx, s.pr)
	return open, err
}

// TestFixByAPerson has a commit that a person pushed to the pull request. It
// stays, and nobody can merge it by accident after a withdrawal.
func TestFixByAPerson(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a")
	first, second := s.candidate("a", "1\n"), s.candidate("a", "2\n")
	s.publish(first)
	branch := trunk.CandidateBranch("a")
	fix := testutil.RunGit(t, s.server.Repo, "commit-tree", "-p", first.Commit, "-m", "fix", first.Commit+"^{tree}")
	testutil.RunGit(t, s.server.Repo, "update-ref", "refs/heads/"+branch, fix)
	if got := s.lookup()["a"].Commit; got != fix {
		t.Errorf("published = %s, want the fix %s", got, fix)
	}
	var taken *trunk.TakenError
	if _, err := s.Publish(ctx, second); !errors.As(err, &taken) || taken.Commit != fix {
		t.Errorf("publish: err = %v, want one that names %s", err, fix)
	}
	if err := s.Withdraw(ctx, "a"); !errors.As(err, &taken) || s.states() != "closed" {
		t.Errorf("withdraw: %v with %s, want a closed pull request and the reason", err, s.states())
	}
	if got := testutil.RunGit(t, s.server.Repo, "rev-parse", branch); got != fix {
		t.Errorf("branch = %s, want %s", got, fix)
	}
}

// TestMergedWithFixByAPerson has a pull request that was merged together with
// the commit of a person. Its task is done, so nothing may wait for anybody.
func TestMergedWithFixByAPerson(t *testing.T) {
	s := newSite(t, "a")
	c := s.candidate("a", "1\n")
	ref := s.publish(c)
	branch := trunk.CandidateBranch("a")
	fix := testutil.RunGit(t, s.server.Repo, "commit-tree", "-p", c.Commit, "-m", "fix", c.Commit+"^{tree}")
	testutil.RunGit(t, s.server.Repo, "update-ref", "refs/heads/"+branch, fix)
	if err := s.server.Merge(ref); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Withdraw(context.Background(), "a"); err != nil || s.states() != "merged" {
			t.Errorf("withdraw: %v with %s, want a merged pull request and no error", err, s.states())
		}
	}
	left := testutil.RunGit(t, s.server.Repo, "for-each-ref", "refs/heads/"+branch) + testutil.RunGit(t, s.dir, "for-each-ref", "refs/spindle")
	if left != "" {
		t.Errorf("left after the merge: %s", left)
	}
}

// TestWithdrawDuringMerge has a person who merges after Withdraw looked for pull
// requests. The server keeps the branch, or it would have closed them.
func TestWithdrawDuringMerge(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a")
	ref := s.publish(s.candidate("a", "a\n"))
	testutil.RunGit(t, s.server.Repo, "config", "receive.denyDeletes", "true")
	s.Server = mergeAfterList{s.server, func() {
		if err := s.server.Merge(ref); err != nil {
			t.Error(err)
		}
	}}
	if err := s.Withdraw(ctx, "a"); !errors.Is(err, land.ErrMerged) || errors.Is(err, trunk.ErrNoAnswer) {
		t.Errorf("err = %v, want ErrMerged", err)
	}
	if state := s.state(); len(state.Closed) != 1 {
		t.Errorf("trunk = %+v, want the closed task", state)
	}
	s.Server = s.server
	testutil.RunGit(t, s.server.Repo, "config", "receive.denyDeletes", "false")
	if err := s.Withdraw(ctx, "a"); err != nil {
		t.Errorf("withdraw again: %v", err)
	}
}

type mergeAfterList struct {
	landtest.Server
	merge func()
}

func (s mergeAfterList) List(ctx context.Context, branch string) ([]land.PullRequest, error) {
	open, err := s.Server.List(ctx, branch)
	s.merge()
	return open, err
}

// TestLookupAsksOnlyForCandidates has other pull requests, which cost nothing.
func TestLookupAsksOnlyForCandidates(t *testing.T) {
	s := newSite(t, "a", "b")
	a := s.candidate("a", "a\n")
	ref := s.publish(a)
	testutil.RunGit(t, s.dir, "push", "-q", "origin", a.Commit+":refs/heads/other", a.Commit+":refs/heads/"+trunk.CandidateBranch("b"))
	if _, err := s.server.Open(context.Background(), land.NewPullRequest{Branch: "other", Base: "main"}); err != nil {
		t.Fatal(err)
	}
	asked := &countingServer{Server: s.server}
	s.Server = asked
	if got := s.lookup(); len(got) != 1 || got["a"] != (land.Published{Commit: a.Commit, Ref: ref}) {
		t.Errorf("published = %+v, want only a", got)
	}
	slices.Sort(asked.branches)
	if want := []string{trunk.CandidateBranch("a"), trunk.CandidateBranch("b")}; !slices.Equal(asked.branches, want) {
		t.Errorf("asked for %q, want %q", asked.branches, want)
	}
}

type countingServer struct {
	landtest.Server
	branches []string
}

func (s *countingServer) List(ctx context.Context, branch string) ([]land.PullRequest, error) {
	s.branches = append(s.branches, branch)
	return s.Server.List(ctx, branch)
}

// TestWithdrawKeepsBranch has a server that lets nobody delete branches.
func TestWithdrawKeepsBranch(t *testing.T) {
	s := newSite(t, "a")
	s.publish(s.candidate("a", "a\n"))
	testutil.RunGit(t, s.server.Repo, "config", "receive.denyDeletes", "true")
	var refused *trunk.RefusedError
	if err := s.Withdraw(context.Background(), "a"); !errors.As(err, &refused) || s.states() != "closed" {
		t.Errorf("pull requests = %s, %v; want a closed one and the refusal", s.states(), err)
	}
}

func TestDescribe(t *testing.T) {
	got := land.Describe(task.Task{ID: "a", Accept: []task.Accept{
		{Rule: "Rows survive", Check: "$SPINDLE_CHECKS/rows.sh"},
		{Rule: "It is fast", Gate: "speed"},
		{Rule: "Order holds", Question: "Which test\nproves it?"},
	}}, "abc", task.Report{
		Summary: "Adds it.\n", Interface: "func A()", NotDone: "None",
		Evidence: []task.Evidence{{Rule: "Order holds", Proof: "TestOrder\nin a_test"}, {Rule: "Rows survive", Proof: "ran it"}, {Rule: "It is fast", Proof: "1 ms"}},
	})
	want := "Task: a\nBuilt from: abc\n\nAdds it.\n\n## Conditions\n\n" +
		"- Rows survive\n  - Check, not run by spindle: `$SPINDLE_CHECKS/rows.sh`\n  - Evidence of the builder: ran it\n" +
		"- It is fast\n  - Gate, not run by spindle: `speed`\n  - Evidence of the builder: 1 ms\n" +
		"- Order holds\n  - Question for the reviewer: Which test\n    proves it?\n  - Evidence of the builder: TestOrder\n    in a_test\n" +
		"\n## Interface\n\nfunc A()\n\n## Not done\n\nNone\n"
	if got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

func TestReadBack(t *testing.T) {
	commit := strings.Repeat("ab", 20)
	report := task.Report{Summary: "Adds it.", Interface: "func A()\n\n## Notes\n\nfunc B()", NotDone: "None"}
	text := land.Describe(task.Task{ID: "a", Accept: []task.Accept{{Rule: "r", Check: "c"}}}, commit, report)
	want := land.Landed{BuiltFrom: commit, Interface: report.Interface}
	for name, message := range map[string]string{
		"as written":       "Title\n\n" + text,
		"squashed by hand": strings.ReplaceAll("Title (#7)\n\n"+text+"\nCo-authored-by: x\n", "\n", "\r\n"),
	} {
		if got := land.ReadBack("a", message); got != want {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
	if got := land.ReadBack("a", "Merge the export\n"); got != (land.Landed{Interface: "Merge the export"}) {
		t.Errorf("an edited message gives %+v, want the whole text", got)
	}
	// A heading like "## Interface" inside Summary must not corrupt Interface.
	tricky := task.Report{Summary: "Before\n\n## Interface\n\nnot the real one", Interface: "real iface", NotDone: "None"}
	trickyText := land.Describe(task.Task{ID: "a", Accept: []task.Accept{{Rule: "r", Check: "c"}}}, commit, tricky)
	if got := land.ReadBack("a", "Title\n\n"+trickyText); got != (land.Landed{BuiltFrom: commit, Interface: "real iface"}) {
		t.Errorf("heading in summary gave %+v", got)
	}
	// A batched landing message with several tasks scopes BuiltFrom and Interface per task.
	commitB := strings.Repeat("cd", 20)
	textB := land.Describe(task.Task{ID: "b", Accept: []task.Accept{{Rule: "r", Check: "c"}}}, commitB,
		task.Report{Summary: "B.", Interface: "func B()", NotDone: "None"})
	batch := "Batch landing\n\n" + text + "\n\n" + textB
	if got := land.ReadBack("a", batch); got != want {
		t.Errorf("batch a: got %+v, want %+v", got, want)
	}
	if got := land.ReadBack("b", batch); got != (land.Landed{BuiltFrom: commitB, Interface: "func B()"}) {
		t.Errorf("batch b: got %+v", got)
	}
	if got := land.ReadBack("c", batch); got != (land.Landed{}) {
		t.Errorf("batch missing c: got %+v, want empty", got)
	}
}

func TestClosingMessageIsFoundBehindAMerge(t *testing.T) {
	s := newSite(t, "a", "b")
	c := s.candidate("a", "a\n")
	if err := s.server.Merge(s.publish(c)); err != nil {
		t.Fatal(err)
	}
	trunkCommit := s.state().Commit
	if trunkCommit == c.Commit {
		t.Fatal("the merge made no commit of its own")
	}
	for id, want := range map[string]string{"a": "a", "b": ""} {
		if got, err := s.trunk.ClosingMessage(context.Background(), trunkCommit, id); err != nil || got != want {
			t.Errorf("closing message of %s = %q, %v; want %q", id, got, err, want)
		}
	}
	// A later commit that packs and deletes docs/spindle/closed/a.tsv must not hide the landing message.
	packed, err := s.trunk.Commit(context.Background(), func(st trunk.State) (trunk.Change, error) {
		return trunk.Change{
			Message: "chore(spindle): pack closed tasks",
			Remove:  []string{"docs/spindle/closed/a.tsv"},
			Put:     []trunk.File{{Path: "docs/spindle/closed.tsv", Data: []byte("packed\n")}},
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.trunk.ClosingMessage(context.Background(), packed, "a"); err != nil || got != "a" {
		t.Errorf("after packing delete: closing message of a = %q, %v; want %q", got, err, "a")
	}
}

func TestGroupPublishUpdateLookupWithdraw(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b")

	// Build two disjoint builder commits (a.txt and b.txt).
	work := func(id, content string) string {
		st := s.state()
		wt := filepath.Join(t.TempDir(), "wt-"+id)
		testutil.RunGit(t, s.dir, "worktree", "add", "-q", "--detach", wt, st.Commit)
		if err := os.WriteFile(filepath.Join(wt, id+".txt"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		testutil.RunGit(t, wt, "add", "-A")
		testutil.RunGit(t, wt, "commit", "-q", "-m", "work "+id)
		return testutil.RunGit(t, wt, "rev-parse", "HEAD")
	}
	workA, workB := work("a", "a\n"), work("b", "b\n")
	candA := land.Candidate{ID: "a", Title: "Add A", Body: "Task: a\nBuilt from: " + workA + "\n\nSummary A"}
	candB := land.Candidate{ID: "b", Title: "Add B", Body: "Task: b\nBuilt from: " + workB + "\n\nSummary B"}

	// 1. Publish task A alone in group "auth-v2" -> opens 1 PR.
	st := s.state()
	titleA, bodyA := land.DescribeGroup("auth-v2", []land.Candidate{candA})
	commitA, err := s.trunk.CombineCandidates(ctx, st, []trunk.Claim{
		{ID: "a", Commit: workA, Date: time.Now(), Message: titleA + "\n\n" + bodyA},
	}, titleA+"\n\n"+bodyA)
	if err != nil {
		t.Fatalf("CombineCandidates(a): %v", err)
	}
	ref1, err := s.PublishGroup(ctx, land.GroupCandidate{Group: "auth-v2", Commit: commitA, Tasks: []land.Candidate{candA}})
	if err != nil {
		t.Fatalf("PublishGroup(a): %v", err)
	}
	pulls, err := s.server.Pulls()
	if err != nil || len(pulls) != 1 {
		t.Fatalf("pulls after A = %d (%v), want 1", len(pulls), err)
	}
	if pulls[0].Branch != "spindle-group/auth-v2" || !strings.Contains(pulls[0].Body, "Summary A") {
		t.Fatalf("PR after A = %+v", pulls[0])
	}

	// Simulate human note outside Spindle markers; must be preserved on update!
	humanBody := "Reviewer note: looks promising!\n\n" + pulls[0].Body
	if _, err := s.server.Edit(ctx, ref1, pulls[0].Title, humanBody); err != nil {
		t.Fatal(err)
	}

	// 2. Publish A + B into the same group -> updates the SAME PR (still 1 PR).
	titleAB, bodyAB := land.DescribeGroup("auth-v2", []land.Candidate{candA, candB})
	commitAB, err := s.trunk.CombineCandidates(ctx, st, []trunk.Claim{
		{ID: "a", Commit: workA, Date: time.Now()},
		{ID: "b", Commit: workB, Date: time.Now()},
	}, titleAB+"\n\n"+bodyAB)
	if err != nil {
		t.Fatalf("CombineCandidates(a, b): %v", err)
	}
	ref2, err := s.PublishGroup(ctx, land.GroupCandidate{Group: "auth-v2", Commit: commitAB, Tasks: []land.Candidate{candA, candB}})
	if err != nil {
		t.Fatalf("PublishGroup(a, b): %v", err)
	}
	if ref2 != ref1 {
		t.Fatalf("PublishGroup(a, b) opened new PR %s, want update to %s", ref2, ref1)
	}
	pulls, _ = s.server.Pulls()
	if len(pulls) != 1 {
		t.Fatalf("pulls after A+B = %d, want 1", len(pulls))
	}
	if !strings.Contains(pulls[0].Body, "Reviewer note: looks promising!") {
		t.Errorf("human note lost on group PR update:\n%s", pulls[0].Body)
	}
	if !strings.Contains(pulls[0].Body, "Summary A") || !strings.Contains(pulls[0].Body, "Summary B") {
		t.Errorf("group PR body missing A or B:\n%s", pulls[0].Body)
	}

	// 3. Lookup & LookupGroups see both tasks mapped to the shared PR.
	pub := s.lookup()
	if pub["a"] != (land.Published{Commit: commitAB, Ref: ref1}) || pub["b"] != (land.Published{Commit: commitAB, Ref: ref1}) {
		t.Errorf("Lookup = %+v, want both a and b -> (%s, %s)", pub, commitAB, ref1)
	}
	groups, err := s.LookupGroups(ctx)
	if err != nil {
		t.Fatalf("LookupGroups: %v", err)
	}
	if gp := groups["auth-v2"]; gp.Ref != ref1 || gp.Commit != commitAB || !slices.Equal(gp.Tasks, []string{"a", "b"}) {
		t.Errorf("LookupGroups = %+v", groups)
	}

	// 4. Withdraw A by republishing only B -> PR stays open with only B.
	titleB, bodyB := land.DescribeGroup("auth-v2", []land.Candidate{candB})
	commitB, err := s.trunk.CombineCandidates(ctx, st, []trunk.Claim{
		{ID: "b", Commit: workB, Date: time.Now()},
	}, titleB+"\n\n"+bodyB)
	if err != nil {
		t.Fatal(err)
	}
	ref3, err := s.PublishGroup(ctx, land.GroupCandidate{Group: "auth-v2", Commit: commitB, Tasks: []land.Candidate{candB}})
	if err != nil || ref3 != ref1 {
		t.Fatalf("republish B = %s, %v; want %s", ref3, err, ref1)
	}
	pub = s.lookup()
	if _, hasA := pub["a"]; hasA || pub["b"].Ref != ref1 {
		t.Errorf("Lookup after removing A = %+v, want only b", pub)
	}

	// 5. Withdraw last task -> closes PR and deletes spindle-group/auth-v2.
	if err := s.WithdrawGroup(ctx, "auth-v2"); err != nil {
		t.Fatalf("WithdrawGroup: %v", err)
	}
	if s.states() != "closed" {
		t.Errorf("states after WithdrawGroup = %q, want closed", s.states())
	}
	if got := s.lookup(); len(got) != 0 {
		t.Errorf("Lookup after WithdrawGroup = %+v, want empty", got)
	}
}

func TestGroupLookupBodyFallbackIgnoresOutsideMarkers(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a")

	// Push a commit to spindle-group/ext from a separate clone so the commit is
	// absent from s.dir's local object store, forcing Lookup to use the PR body
	// fallback.
	other := filepath.Join(t.TempDir(), "other")
	testutil.RunGit(t, t.TempDir(), "clone", "-q", s.server.Repo, other)
	if err := os.WriteFile(filepath.Join(other, "ext.txt"), []byte("ext\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, other, "add", "ext.txt")
	testutil.RunGit(t, other, "commit", "-q", "-m", "ext commit")
	testutil.RunGit(t, other, "push", "-q", "origin", "HEAD:refs/heads/spindle-group/ext")

	// Open a PR whose body has a human "Task: spoofed" line OUTSIDE Spindle
	// markers and only "Task: a" INSIDE Spindle markers.
	body := "Task: spoofed-above\n\n" +
		"<!-- spindle:begin 000000000000, replaced by spindle down to the end mark; write above or below -->\n" +
		"Task: a\n" +
		"<!-- spindle:end -->\n\n" +
		"Task: spoofed-below\n"
	url, err := s.server.Open(ctx, land.NewPullRequest{
		Branch: "spindle-group/ext", Base: "main", Title: "[ext] Add A", Body: body,
	})
	if err != nil {
		t.Fatalf("open PR: %v", err)
	}

	pub := s.lookup()
	if pub["a"].Ref != url {
		t.Fatalf("Lookup missing real task a: %+v", pub)
	}
	if _, ok := pub["spoofed-above"]; ok {
		t.Errorf("Lookup matched human line above markers: %+v", pub)
	}
	if _, ok := pub["spoofed-below"]; ok {
		t.Errorf("Lookup matched human line below markers: %+v", pub)
	}
}
