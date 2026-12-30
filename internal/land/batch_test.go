package land_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

// candidateFiles builds a real candidate commit on top of the current trunk
// state with arbitrary file edits and an optional Describe body.
func (s *site) candidateFiles(id string, files map[string]string, iface string) land.Candidate {
	s.t.Helper()
	state := s.state()
	wt := filepath.Join(s.t.TempDir(), "wt")
	testutil.RunGit(s.t, s.dir, "worktree", "add", "-q", "--detach", wt, state.Commit)
	for rel, content := range files {
		full := filepath.Join(wt, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			s.t.Fatal(err)
		}
	}
	testutil.RunGit(s.t, wt, "add", "-A")
	testutil.RunGit(s.t, wt, "commit", "-q", "-m", "work "+id)
	work := testutil.RunGit(s.t, wt, "rev-parse", "HEAD")
	body := "Body of " + id
	if iface != "" {
		body = land.Describe(
			task.Task{ID: id, Accept: []task.Accept{{Rule: "passes", Check: "true"}}},
			work,
			task.Report{Summary: "Implements " + id, Interface: iface, NotDone: "None"},
		)
	}
	commit, err := s.trunk.Candidate(context.Background(), state, trunk.Claim{
		ID:      id,
		Commit:  work,
		Date:    time.Now(),
		Message: id,
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return land.Candidate{
		ID:     id,
		Commit: commit,
		Title:  "Title of " + id,
		Body:   body,
	}
}

func (s *site) readFileAt(commit, path string) (string, bool) {
	s.t.Helper()
	entries, err := s.trunk.Files(context.Background(), commit, path)
	if err != nil || len(entries) == 0 {
		return "", false
	}
	return string(entries[0].Data), true
}

func (s *site) pushExternalCommit(filename, content string) string {
	s.t.Helper()
	state := s.state()
	wt := filepath.Join(s.t.TempDir(), "ext")
	testutil.RunGit(s.t, s.dir, "worktree", "add", "-q", "--detach", wt, state.Commit)
	if err := os.WriteFile(filepath.Join(wt, filename), []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
	testutil.RunGit(s.t, wt, "add", "-A")
	testutil.RunGit(s.t, wt, "commit", "-q", "-m", "external push")
	extCommit := testutil.RunGit(s.t, wt, "rev-parse", "HEAD")
	if err := s.trunk.PushTrunk(context.Background(), extCommit); err != nil {
		s.t.Fatal(err)
	}
	return extCommit
}

func TestBatchLandFourDisjointCleanInOneVerifyRun(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	// Leave a dirty untracked file and record HEAD in the clone to prove
	// batch assembly touches no checkout or index.
	headBefore := testutil.RunGit(t, s.dir, "rev-parse", "HEAD")
	dirtyPath := filepath.Join(s.dir, "local-untracked.tmp")
	if err := os.WriteFile(dirtyPath, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cands := []land.Candidate{
		s.candidateFiles("a", map[string]string{"a.txt": "alpha\n"}, "func A()"),
		s.candidateFiles("b", map[string]string{"b.txt": "beta\n"}, "func B()"),
		s.candidateFiles("c", map[string]string{"c.txt": "gamma\n"}, "func C()"),
		s.candidateFiles("d", map[string]string{"d.txt": "delta\n"}, "func D()"),
	}

	var verifiedCommits []string
	backend := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, commit string) error {
		verifiedCommits = append(verifiedCommits, commit)
		for _, pair := range [][2]string{
			{"a.txt", "alpha\n"},
			{"b.txt", "beta\n"},
			{"c.txt", "gamma\n"},
			{"d.txt", "delta\n"},
		} {
			got, ok := s.readFileAt(commit, pair[0])
			if !ok || got != pair[1] {
				return fmt.Errorf("missing or wrong %s in batch commit: got %q (%v)", pair[0], got, ok)
			}
		}
		return nil
	})

	res, err := backend.SubmitBatch(ctx, cands)
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}

	// Prove 4 clean tasks verified in 1 single run (75% verify-run reduction).
	if res.Stats.VerifyRuns != 1 {
		t.Fatalf("VerifyRuns = %d, want 1", res.Stats.VerifyRuns)
	}
	if res.Stats.BatchesAttempted != 1 || res.Stats.Bisections != 0 {
		t.Fatalf("Stats = %+v, want BatchesAttempted=1 Bisections=0", res.Stats)
	}
	if res.Stats.LandedCount != 4 || res.Stats.RejectedCount != 0 || res.Stats.DeferredCount != 0 {
		t.Fatalf("Stats = %+v, want Landed=4 Rejected=0 Deferred=0", res.Stats)
	}
	if len(verifiedCommits) != 1 || len(res.Landed) != 4 || len(res.Rejected) != 0 || len(res.Deferred) != 0 || len(res.Moved) != 0 {
		t.Fatalf("unexpected result lengths: verified=%d landed=%d rejected=%d deferred=%d moved=%d",
			len(verifiedCommits), len(res.Landed), len(res.Rejected), len(res.Deferred), len(res.Moved))
	}

	// Check remote trunk has all 4 work files, all 4 closing files, and 0 open tasks.
	st := s.state()
	if len(st.Folders) != 0 || len(st.Closed) != 4 {
		t.Fatalf("trunk state: open=%d closed=%d, want 0 open and 4 closed", len(st.Folders), len(st.Closed))
	}
	for id, wantContent := range map[string]string{
		"a": "alpha\n",
		"b": "beta\n",
		"c": "gamma\n",
		"d": "delta\n",
	} {
		got, ok := s.readFileAt(st.Commit, id+".txt")
		if !ok || got != wantContent {
			t.Errorf("trunk %s.txt = %q (%v), want %q", id, got, ok, wantContent)
		}
		out := res.Outcomes[id]
		if out.Outcome != land.OutcomeLanded || out.Commit != st.Commit {
			t.Errorf("outcome[%s] = %+v, want OutcomeLanded at %s", id, out, st.Commit)
		}
		// ClosingMessage + ReadBack resolves each task independently from the batch commit.
		msg, err := s.trunk.ClosingMessage(ctx, st.Commit, id)
		if err != nil {
			t.Fatalf("ClosingMessage(%s): %v", id, err)
		}
		rb := land.ReadBack(id, msg)
		wantIface := "func " + strings.ToUpper(id) + "()"
		if rb.Interface != wantIface || rb.BuiltFrom == "" {
			t.Errorf("ReadBack(%s) = %+v, want Interface=%q and non-empty BuiltFrom", id, rb, wantIface)
		}
	}

	// Fresh BatchBackend instance also reports OutcomeLanded via Lookup.
	fresh := land.NewBatchBackend(s.trunk, 4, nil)
	for _, c := range cands {
		out, _, err := fresh.Lookup(ctx, c)
		if err != nil || out != land.OutcomeLanded {
			t.Errorf("fresh Lookup(%s) = %v, %v; want OutcomeLanded", c.ID, out, err)
		}
	}

	// Local checkout and dirty untracked file were never touched.
	if headAfter := testutil.RunGit(t, s.dir, "rev-parse", "HEAD"); headAfter != headBefore {
		t.Errorf("clone HEAD changed from %s to %s", headBefore, headAfter)
	}
	if data, err := os.ReadFile(dirtyPath); err != nil || string(data) != "keep me\n" {
		t.Errorf("dirty untracked file altered: %q, %v", string(data), err)
	}
}

func TestBatchLandBisectsSingleCulpritTask3(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	cands := []land.Candidate{
		s.candidateFiles("a", map[string]string{"a.txt": "ok\n"}, ""),
		s.candidateFiles("b", map[string]string{"b.txt": "ok\n"}, ""),
		s.candidateFiles("c", map[string]string{"c.txt": "BROKEN\n"}, ""),
		s.candidateFiles("d", map[string]string{"d.txt": "ok\n"}, ""),
	}

	errCulprit := errors.New("test suite failed in c.txt: unexpected BROKEN")
	backend := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, commit string) error {
		if content, ok := s.readFileAt(commit, "c.txt"); ok && strings.Contains(content, "BROKEN") {
			return errCulprit
		}
		return nil
	})

	res, err := backend.SubmitBatch(ctx, cands)
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}

	if res.Stats.Bisections != 2 {
		t.Errorf("Bisections = %d, want 2 (split [a,b,c,d] then [c,d])", res.Stats.Bisections)
	}
	if res.Stats.LandedCount != 3 || res.Stats.RejectedCount != 1 || res.Stats.DeferredCount != 0 {
		t.Fatalf("Stats = %+v, want Landed=3 Rejected=1 Deferred=0", res.Stats)
	}

	for _, id := range []string{"a", "b", "d"} {
		if got := res.Outcomes[id].Outcome; got != land.OutcomeLanded {
			t.Errorf("outcome[%s] = %v, want OutcomeLanded", id, got)
		}
	}
	outC := res.Outcomes["c"]
	if outC.Outcome != land.OutcomeRejected {
		t.Fatalf("outcome[c] = %+v, want OutcomeRejected", outC)
	}
	if !errors.Is(outC.Err, errCulprit) || !strings.Contains(outC.Detail, errCulprit.Error()) {
		t.Errorf("outcome[c] error/detail = (%v, %q), want %v", outC.Err, outC.Detail, errCulprit)
	}

	// Lookup on backend remembers c's exact rejection detail.
	lookupC, detailC, err := backend.Lookup(ctx, cands[2])
	if err != nil || lookupC != land.OutcomeRejected || !strings.Contains(detailC, errCulprit.Error()) {
		t.Errorf("Lookup(c) = (%v, %q, %v), want OutcomeRejected with culprit detail", lookupC, detailC, err)
	}

	// Remote trunk contains a, b, d and NEVER contains c.
	st := s.state()
	if len(st.Closed) != 3 || len(st.Folders) != 1 || st.Folders[0].ID() != "c" {
		t.Fatalf("trunk state: open=%d closed=%d, want only c open and a,b,d closed", len(st.Folders), len(st.Closed))
	}
	for _, present := range []string{"a.txt", "b.txt", "d.txt"} {
		if _, ok := s.readFileAt(st.Commit, present); !ok {
			t.Errorf("expected %s on remote main", present)
		}
	}
	if _, ok := s.readFileAt(st.Commit, "c.txt"); ok {
		t.Errorf("broken c.txt must never be pushed to remote main")
	}
}

func TestBatchLandBisectsCrossTaskSemanticConflict(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	// Task a introduces API=v2 in api.txt; task c calls USE=v1 in caller.txt.
	// Disjoint files (merge-tree is clean), and each task would pass alone on
	// base, but once a lands on trunk, c fails semantically against a!
	cands := []land.Candidate{
		s.candidateFiles("a", map[string]string{"api.txt": "API=v2\n"}, ""),
		s.candidateFiles("b", map[string]string{"b.txt": "ok\n"}, ""),
		s.candidateFiles("c", map[string]string{"caller.txt": "USE=v1\n"}, ""),
		s.candidateFiles("d", map[string]string{"d.txt": "ok\n"}, ""),
	}

	errSemantic := errors.New("compile error: caller.txt uses v1 against API=v2")
	backend := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, commit string) error {
		api, hasAPI := s.readFileAt(commit, "api.txt")
		caller, hasCaller := s.readFileAt(commit, "caller.txt")
		if hasAPI && hasCaller && strings.Contains(api, "API=v2") && strings.Contains(caller, "USE=v1") {
			return errSemantic
		}
		return nil
	})

	res, err := backend.SubmitBatch(ctx, cands)
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}

	if res.Stats.LandedCount != 3 || res.Stats.RejectedCount != 1 {
		t.Fatalf("Stats = %+v, want Landed=3 Rejected=1", res.Stats)
	}
	for _, id := range []string{"a", "b", "d"} {
		if got := res.Outcomes[id].Outcome; got != land.OutcomeLanded {
			t.Errorf("outcome[%s] = %v, want OutcomeLanded", id, got)
		}
	}
	if outC := res.Outcomes["c"]; outC.Outcome != land.OutcomeRejected || !errors.Is(outC.Err, errSemantic) {
		t.Errorf("outcome[c] = %+v, want OutcomeRejected with %v", outC, errSemantic)
	}

	// Remote main has api.txt, b.txt, d.txt, and never caller.txt.
	st := s.state()
	if _, ok := s.readFileAt(st.Commit, "api.txt"); !ok {
		t.Errorf("expected api.txt on remote main")
	}
	if _, ok := s.readFileAt(st.Commit, "caller.txt"); ok {
		t.Errorf("semantically broken caller.txt must not be on remote main")
	}
}

func TestBatchLandDefersConflictingCandidateAndLandsDisjointInOneRun(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	// Seed a shared file on trunk so both a and c modify the same line.
	s.pushExternalCommit("shared.txt", "base line\n")

	cands := []land.Candidate{
		s.candidateFiles("a", map[string]string{"shared.txt": "from a\n", "a.txt": "a\n"}, ""),
		s.candidateFiles("b", map[string]string{"b.txt": "b\n"}, ""),
		s.candidateFiles("c", map[string]string{"shared.txt": "from c\n", "c.txt": "c\n"}, ""),
		s.candidateFiles("d", map[string]string{"d.txt": "d\n"}, ""),
	}

	backend := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, _ string) error {
		return nil
	})

	res, err := backend.SubmitBatch(ctx, cands)
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}

	// The 3 disjoint tasks [a, b, d] land in 1 single verify run; c is deferred cleanly.
	if res.Stats.VerifyRuns != 1 || res.Stats.Bisections != 0 {
		t.Fatalf("Stats = %+v, want VerifyRuns=1 Bisections=0", res.Stats)
	}
	if res.Stats.LandedCount != 3 || res.Stats.DeferredCount != 1 || res.Stats.RejectedCount != 0 {
		t.Fatalf("Stats = %+v, want Landed=3 Deferred=1 Rejected=0", res.Stats)
	}
	if len(res.Deferred) != 1 || res.Deferred[0].ID != "c" {
		t.Fatalf("Deferred = %+v, want [c]", res.Deferred)
	}
	outC := res.Outcomes["c"]
	if outC.Outcome != land.OutcomePending || !strings.Contains(outC.Detail, "shared.txt") {
		t.Errorf("outcome[c] = %+v, want OutcomePending mentioning shared.txt", outC)
	}

	st := s.state()
	if got, ok := s.readFileAt(st.Commit, "shared.txt"); !ok || got != "from a\n" {
		t.Errorf("shared.txt on main = %q (%v), want %q", got, ok, "from a\n")
	}
	if _, ok := s.readFileAt(st.Commit, "c.txt"); ok {
		t.Errorf("deferred c.txt must not be on main")
	}
	if len(st.Closed) != 3 || len(st.Folders) != 1 || st.Folders[0].ID() != "c" {
		t.Errorf("trunk state: open=%d closed=%d, want only c open", len(st.Folders), len(st.Closed))
	}
}

func TestBatchLandBisectsTwoCulpritsInFourTaskBatch(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	cands := []land.Candidate{
		s.candidateFiles("a", map[string]string{"a.txt": "ok\n"}, ""),
		s.candidateFiles("b", map[string]string{"b.txt": "FAIL_B\n"}, ""),
		s.candidateFiles("c", map[string]string{"c.txt": "ok\n"}, ""),
		s.candidateFiles("d", map[string]string{"d.txt": "FAIL_D\n"}, ""),
	}

	errB := errors.New("b failed unit tests")
	errD := errors.New("d failed integration tests")
	backend := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, commit string) error {
		if data, ok := s.readFileAt(commit, "b.txt"); ok && strings.Contains(data, "FAIL_B") {
			return errB
		}
		if data, ok := s.readFileAt(commit, "d.txt"); ok && strings.Contains(data, "FAIL_D") {
			return errD
		}
		return nil
	})

	res, err := backend.SubmitBatch(ctx, cands)
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}

	if res.Stats.LandedCount != 2 || res.Stats.RejectedCount != 2 || res.Stats.DeferredCount != 0 {
		t.Fatalf("Stats = %+v, want Landed=2 Rejected=2 Deferred=0", res.Stats)
	}
	if res.Stats.Bisections != 3 {
		t.Errorf("Bisections = %d, want 3", res.Stats.Bisections)
	}
	for _, id := range []string{"a", "c"} {
		if got := res.Outcomes[id].Outcome; got != land.OutcomeLanded {
			t.Errorf("outcome[%s] = %v, want OutcomeLanded", id, got)
		}
	}
	if outB := res.Outcomes["b"]; outB.Outcome != land.OutcomeRejected || !errors.Is(outB.Err, errB) {
		t.Errorf("outcome[b] = %+v, want OutcomeRejected with %v", outB, errB)
	}
	if outD := res.Outcomes["d"]; outD.Outcome != land.OutcomeRejected || !errors.Is(outD.Err, errD) {
		t.Errorf("outcome[d] = %+v, want OutcomeRejected with %v", outD, errD)
	}

	st := s.state()
	var openIDs []string
	for _, f := range st.Folders {
		openIDs = append(openIDs, f.ID())
	}
	slices.Sort(openIDs)
	if !slices.Equal(openIDs, []string{"b", "d"}) || len(st.Closed) != 2 {
		t.Fatalf("trunk open=%v closed=%d, want open=[b d] closed=2", openIDs, len(st.Closed))
	}
	if _, ok := s.readFileAt(st.Commit, "b.txt"); ok {
		t.Errorf("culprit b.txt must not be on main")
	}
	if _, ok := s.readFileAt(st.Commit, "d.txt"); ok {
		t.Errorf("culprit d.txt must not be on main")
	}
}

func TestBatchLandConcurrentTrunkMoveReturnsOutcomeMoved(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	cands := []land.Candidate{
		s.candidate("a", "a\n"),
		s.candidate("b", "b\n"),
		s.candidate("c", "c\n"),
		s.candidate("d", "d\n"),
	}

	var extCommit string
	backend := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, _ string) error {
		// Simulate another pusher advancing remote trunk while verification runs.
		extCommit = s.pushExternalCommit("concurrent.txt", "external\n")
		return nil
	})

	res, err := backend.SubmitBatch(ctx, cands)
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}

	if len(res.Moved) != 4 || len(res.Landed) != 0 || len(res.Rejected) != 0 {
		t.Fatalf("got moved=%d landed=%d rejected=%d, want 4/0/0", len(res.Moved), len(res.Landed), len(res.Rejected))
	}
	for _, c := range cands {
		out := res.Outcomes[c.ID]
		if out.Outcome != land.OutcomeMoved || !errors.Is(out.Err, trunk.ErrMoved) {
			t.Errorf("outcome[%s] = %+v, want OutcomeMoved with ErrMoved", c.ID, out)
		}
	}

	// Remote trunk must still point to extCommit (never force-overwritten).
	st := s.state()
	if st.Commit != extCommit {
		t.Fatalf("remote trunk = %s, want external commit %s", st.Commit, extCommit)
	}
	if got, ok := s.readFileAt(st.Commit, "concurrent.txt"); !ok || got != "external\n" {
		t.Errorf("concurrent.txt = %q (%v), want external commit preserved", got, ok)
	}
}

func TestBatchLandConcurrentTrunkMoveMidBisect(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	cands := []land.Candidate{
		s.candidateFiles("a", map[string]string{"a.txt": "ok\n"}, ""),
		s.candidateFiles("b", map[string]string{"b.txt": "ok\n"}, ""),
		s.candidateFiles("c", map[string]string{"c.txt": "ok\n"}, ""),
		s.candidateFiles("d", map[string]string{"d.txt": "ok\n"}, ""),
	}

	// First verify (all 4) fails transiently to force bisection; left half [a, b]
	// passes and pushes; during right half [c, d] verify, an external push lands!
	var calls atomic.Int32
	var extCommit string
	backend := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, _ string) error {
		n := calls.Add(1)
		switch n {
		case 1:
			return errors.New("force bisect")
		case 2:
			return nil // left [a, b] passes and pushes
		case 3:
			extCommit = s.pushExternalCommit("mid-bisect.txt", "ext\n")
			return nil // right [c, d] passes verify, then push hits ErrMoved
		default:
			return nil
		}
	})

	res, err := backend.SubmitBatch(ctx, cands)
	if err != nil {
		t.Fatalf("SubmitBatch: %v", err)
	}

	for _, id := range []string{"a", "b"} {
		if got := res.Outcomes[id].Outcome; got != land.OutcomeLanded {
			t.Errorf("outcome[%s] = %v, want OutcomeLanded", id, got)
		}
	}
	for _, id := range []string{"c", "d"} {
		if got := res.Outcomes[id].Outcome; got != land.OutcomeMoved {
			t.Errorf("outcome[%s] = %v, want OutcomeMoved", id, got)
		}
	}
	st := s.state()
	if st.Commit != extCommit {
		t.Fatalf("remote trunk = %s, want %s", st.Commit, extCommit)
	}
	// Both left half files and external commit are preserved on main.
	for _, f := range []string{"a.txt", "b.txt", "mid-bisect.txt"} {
		if _, ok := s.readFileAt(st.Commit, f); !ok {
			t.Errorf("expected %s on trunk", f)
		}
	}
}

func TestBatchLandContextCancelAndVerifyTimeout(t *testing.T) {
	t.Run("context cancelled during verify", func(t *testing.T) {
		s := newSite(t, "a", "b", "c", "d")
		baseBefore := s.state().Commit
		cands := []land.Candidate{
			s.candidate("a", "a\n"),
			s.candidate("b", "b\n"),
			s.candidate("c", "c\n"),
			s.candidate("d", "d\n"),
		}

		ctx, cancel := context.WithCancel(context.Background())
		backend := land.NewBatchBackend(s.trunk, 4, func(vctx context.Context, _ string) error {
			cancel()
			return vctx.Err()
		})

		res, err := backend.SubmitBatch(ctx, cands)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if res.Stats.VerifyRuns != 1 || res.Stats.Bisections != 0 || res.Stats.LandedCount != 0 || res.Stats.RejectedCount != 0 || res.Stats.DeferredCount != 0 {
			t.Fatalf("Stats = %+v, want VerifyRuns=1 and all other counts 0", res.Stats)
		}
		if after := s.state().Commit; after != baseBefore {
			t.Fatalf("trunk advanced to %s after cancellation, want %s", after, baseBefore)
		}
	})

	t.Run("verify timeout aborts cleanly without pushing or rejecting", func(t *testing.T) {
		s := newSite(t, "a", "b")
		baseBefore := s.state().Commit
		cands := []land.Candidate{
			s.candidate("a", "a\n"),
			s.candidate("b", "b\n"),
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		backend := land.NewBatchBackend(s.trunk, 4, func(vctx context.Context, _ string) error {
			<-vctx.Done()
			return vctx.Err()
		})

		res, err := backend.SubmitBatch(ctx, cands)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		if res.Stats.Bisections != 0 || res.Stats.RejectedCount != 0 || res.Stats.LandedCount != 0 {
			t.Fatalf("Stats = %+v, want no bisections/rejections/lands", res.Stats)
		}
		if after := s.state().Commit; after != baseBefore {
			t.Fatalf("trunk advanced to %s after timeout, want %s", after, baseBefore)
		}
	})
}

func TestBatchBackendCompatibilityAndBatchSizeLimit(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d", "bad")

	// Default BatchSize (0 -> 4) and clamped negative (< 0 -> 1).
	if got := (&land.BatchBackend{Trunk: s.trunk}).Lanes(); got != land.DefaultBatchSize {
		t.Errorf("default Lanes = %d, want %d", got, land.DefaultBatchSize)
	}
	if got := land.NewBatchBackend(s.trunk, -3, nil).Lanes(); got != 1 {
		t.Errorf("negative BatchSize Lanes = %d, want 1", got)
	}

	// Verify land.Backend interface compatibility with BatchSize=2.
	errBad := errors.New("bad task failed checks")
	bb := land.NewBatchBackend(s.trunk, 2, func(_ context.Context, commit string) error {
		if _, ok := s.readFileAt(commit, "bad.txt"); ok {
			return errBad
		}
		return nil
	})
	var iface land.Backend = bb
	if iface.Lanes() != 2 {
		t.Fatalf("Lanes = %d, want 2", iface.Lanes())
	}
	base, err := iface.Base(ctx)
	if err != nil || base == "" {
		t.Fatalf("Base = %q, %v", base, err)
	}

	candA := s.candidate("a", "a\n")
	candB := s.candidate("b", "b\n")
	candC := s.candidate("c", "c\n")
	candD := s.candidate("d", "d\n")
	candBad := s.candidate("bad", "bad\n")

	if !iface.Current(land.Proof{Task: "a", Base: base, Commit: candA.Commit}, base) {
		t.Errorf("Current returned false for matching base")
	}
	if iface.Current(land.Proof{Task: "a", Base: "stale", Commit: candA.Commit}, base) {
		t.Errorf("Current returned true for stale base")
	}

	// Single-candidate Submit rejection through land.Backend interface.
	if err := iface.Submit(ctx, candBad); !errors.Is(err, errBad) {
		t.Fatalf("Submit(bad) = %v, want error wrapping %v", err, errBad)
	}
	outBad, detailBad, err := iface.Lookup(ctx, candBad)
	if err != nil || outBad != land.OutcomeRejected || !strings.Contains(detailBad, errBad.Error()) {
		t.Fatalf("Lookup(bad) = (%v, %q, %v), want OutcomeRejected", outBad, detailBad, err)
	}

	// Submit 4 clean tasks through BatchSize=2 -> lands 2, defers 2; second pass lands remaining 2.
	res1, err := bb.SubmitBatch(ctx, []land.Candidate{candA, candB, candC, candD})
	if err != nil {
		t.Fatalf("SubmitBatch pass 1: %v", err)
	}
	if res1.Stats.VerifyRuns != 1 || res1.Stats.LandedCount != 2 || res1.Stats.DeferredCount != 2 {
		t.Fatalf("pass 1 stats = %+v, want VerifyRuns=1 Landed=2 Deferred=2", res1.Stats)
	}
	res2, err := bb.SubmitBatch(ctx, res1.Deferred)
	if err != nil {
		t.Fatalf("SubmitBatch pass 2: %v", err)
	}
	if res2.Stats.VerifyRuns != 1 || res2.Stats.LandedCount != 2 || res2.Stats.DeferredCount != 0 {
		t.Fatalf("pass 2 stats = %+v, want VerifyRuns=1 Landed=2 Deferred=0", res2.Stats)
	}

	// Cumulative stats: 1 (bad) + 1 (a,b) + 1 (c,d) = 3 verify runs for 5 tasks (2 runs for 4 clean tasks = 50% reduction).
	cum := bb.Stats()
	if cum.VerifyRuns != 3 || cum.LandedCount != 4 || cum.RejectedCount != 1 {
		t.Fatalf("cumulative stats = %+v, want VerifyRuns=3 Landed=4 Rejected=1", cum)
	}

	// Re-submitting an already-landed candidate via Backend.Submit is idempotent
	// (0 extra verify runs, and does not inflate LandedCount).
	if err := iface.Submit(ctx, candA); err != nil {
		t.Fatalf("idempotent Submit(a): %v", err)
	}
	if after := bb.Stats(); after.VerifyRuns != 3 || after.LandedCount != 4 {
		t.Errorf("already-landed candidate mutated stats: %+v, want VerifyRuns=3 LandedCount=4", after)
	}
}

func TestBatchLandConvenienceAndValidation(t *testing.T) {
	ctx := context.Background()
	if _, err := land.BatchLand(ctx, nil, 4, nil, nil); err == nil {
		t.Errorf("expected error for nil trunk")
	}
	s := newSite(t, "a", "b")
	if _, err := land.BatchLand(ctx, s.trunk, 4, nil, []land.Candidate{{ID: "", Commit: "abc"}}); err == nil {
		t.Errorf("expected error for empty candidate ID")
	}
	if _, err := land.BatchLand(ctx, s.trunk, 4, nil, []land.Candidate{{ID: "a", Commit: ""}}); err == nil {
		t.Errorf("expected error for empty candidate commit")
	}
	if _, err := land.BatchLand(ctx, s.trunk, 4, nil, []land.Candidate{{ID: "a", Commit: "--option"}}); err == nil {
		t.Errorf("expected error for leading-dash candidate commit")
	}

	// Empty candidate slice succeeds with zero verify runs.
	emptyRes, err := land.BatchLand(ctx, s.trunk, 4, func(_ context.Context, _ string) error {
		t.Fatal("Verify must not be called for empty candidate slice")
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("SubmitBatch(nil): %v", err)
	}
	if emptyRes.Stats != (land.Stats{}) || len(emptyRes.Ordered) != 0 {
		t.Fatalf("emptyRes = %+v, want zero stats and empty Ordered", emptyRes)
	}

	// BatchSize == 1 lands one candidate and defers the rest.
	cands := []land.Candidate{s.candidate("a", "a\n"), s.candidate("b", "b\n")}
	res1, err := land.BatchLand(ctx, s.trunk, 1, func(_ context.Context, _ string) error { return nil }, cands)
	if err != nil {
		t.Fatalf("BatchLand(batchSize=1): %v", err)
	}
	if res1.Stats.VerifyRuns != 1 || res1.Stats.LandedCount != 1 || res1.Stats.DeferredCount != 1 {
		t.Fatalf("BatchSize=1 stats = %+v, want VerifyRuns=1 Landed=1 Deferred=1", res1.Stats)
	}
	if len(res1.Landed) != 1 || res1.Landed[0].ID != "a" || len(res1.Deferred) != 1 || res1.Deferred[0].ID != "b" {
		t.Fatalf("BatchSize=1 landed=%v deferred=%v, want [a] / [b]", res1.Landed, res1.Deferred)
	}
}

func TestBatchLandReadBackEdgeCases(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c")

	// Task a: empty NotDone + embedded "Task: b" and "Task: foo" in Summary + CRLF endings.
	candA := s.candidateFiles("a", map[string]string{"a.txt": "a\n"}, "")
	workA := strings.Repeat("aa", 20)
	bodyA := land.Describe(
		task.Task{ID: "a", Accept: []task.Accept{{Rule: "ok", Check: "true"}}},
		workA,
		task.Report{
			Summary:   "Fixes issue.\nTask: b\nTask: foo\nMore summary.",
			Interface: "func Alpha()",
			NotDone:   "",
		},
	)
	candA.Body = strings.ReplaceAll(bodyA, "\n", "\r\n")
	candA.Title = "Title A\nwith newline"

	// Task b: normal Describe with empty NotDone; must not be hijacked by "Task: b" in a's Summary.
	candB := s.candidateFiles("b", map[string]string{"b.txt": "b\n"}, "")
	workB := strings.Repeat("bb", 20)
	candB.Body = land.Describe(
		task.Task{ID: "b", Accept: []task.Accept{{Rule: "ok", Check: "true"}}},
		workB,
		task.Report{
			Summary:   "Implements B.",
			Interface: "func Beta()",
			NotDone:   "",
		},
	)

	// Task c: non-Describe body that happens to contain "Task: c" on a later line.
	candC := s.candidateFiles("c", map[string]string{"c.txt": "c\n"}, "")
	candC.Title = "Title C\nline two"
	candC.Body = "Prologue line\nTask: c\nEpilogue line"

	res, err := land.BatchLand(ctx, s.trunk, 4, nil, []land.Candidate{candA, candB, candC})
	if err != nil {
		t.Fatalf("BatchLand: %v", err)
	}
	if res.Stats.LandedCount != 3 {
		t.Fatalf("LandedCount = %d, want 3", res.Stats.LandedCount)
	}

	st := s.state()
	msgA, err := s.trunk.ClosingMessage(ctx, st.Commit, "a")
	if err != nil {
		t.Fatalf("ClosingMessage(a): %v", err)
	}
	if rbA := land.ReadBack("a", msgA); rbA != (land.Landed{BuiltFrom: workA, Interface: "func Alpha()"}) {
		t.Errorf("ReadBack(a) = %+v, want BuiltFrom=%s Interface=%q\nmsg:\n%s", rbA, workA, "func Alpha()", msgA)
	}

	msgB, err := s.trunk.ClosingMessage(ctx, st.Commit, "b")
	if err != nil {
		t.Fatalf("ClosingMessage(b): %v", err)
	}
	if rbB := land.ReadBack("b", msgB); rbB != (land.Landed{BuiltFrom: workB, Interface: "func Beta()"}) {
		t.Errorf("ReadBack(b) = %+v, want BuiltFrom=%s Interface=%q\nmsg:\n%s", rbB, workB, "func Beta()", msgB)
	}

	msgC, err := s.trunk.ClosingMessage(ctx, st.Commit, "c")
	if err != nil {
		t.Fatalf("ClosingMessage(c): %v", err)
	}
	rbC := land.ReadBack("c", msgC)
	if !strings.Contains(rbC.Interface, "Prologue line") || !strings.Contains(rbC.Interface, "Title: Title C line two") {
		t.Errorf("ReadBack(c) = %+v, want preserved prologue and collapsed Title", rbC)
	}
}

func TestBatchLandStaleCandidateLeavesTaskFilesDeferred(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b")

	// Build candidate a on B0 (when docs/spindle/tasks/a only has task.toml).
	candA := s.candidateFiles("a", map[string]string{"a.txt": "a\n"}, "")

	// Intervening trunk commit adds docs/spindle/tasks/a/spec.md (e.g. task updated).
	s.pushExternalCommit("docs/spindle/tasks/a/spec.md", "updated spec\n")

	// Build candidate b on the new trunk tip B1.
	candB := s.candidateFiles("b", map[string]string{"b.txt": "b\n"}, "")

	res, err := land.BatchLand(ctx, s.trunk, 4, func(_ context.Context, _ string) error { return nil }, []land.Candidate{candA, candB})
	if err != nil {
		t.Fatalf("BatchLand: %v", err)
	}

	if res.Stats.LandedCount != 1 || res.Stats.DeferredCount != 1 || res.Stats.VerifyRuns != 1 {
		t.Fatalf("Stats = %+v, want Landed=1 Deferred=1 VerifyRuns=1", res.Stats)
	}
	outA := res.Outcomes["a"]
	var ce *trunk.ConflictError
	if outA.Outcome != land.OutcomePending || !errors.As(outA.Err, &ce) || !strings.Contains(outA.Detail, "docs/spindle/tasks/a/spec.md") {
		t.Fatalf("outcome[a] = %+v, want OutcomePending with ConflictError naming docs/spindle/tasks/a/spec.md", outA)
	}
	if res.Outcomes["b"].Outcome != land.OutcomeLanded {
		t.Fatalf("outcome[b] = %+v, want OutcomeLanded", res.Outcomes["b"])
	}

	// Trunk must NOT contain docs/spindle/closed/a.tsv alongside docs/spindle/tasks/a/spec.md.
	st := s.state()
	if len(st.Closed) != 1 || st.Closed[0].ID != "b" {
		t.Fatalf("closed = %+v, want only [b]", st.Closed)
	}
	if len(st.Folders) != 1 || st.Folders[0].ID() != "a" {
		t.Fatalf("folders = %+v, want only [a] still open", st.Folders)
	}
}

func TestBatchLandDuplicateTaskIDs(t *testing.T) {
	ctx := context.Background()

	t.Run("duplicate identical rejected candidate preserves Lookup rejection", func(t *testing.T) {
		s := newSite(t, "a")
		candA := s.candidate("a", "bad\n")
		errFail := errors.New("a failed verify")
		bb := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, _ string) error {
			return errFail
		})

		res, err := bb.SubmitBatch(ctx, []land.Candidate{candA, candA})
		if err != nil {
			t.Fatalf("SubmitBatch: %v", err)
		}
		if res.Outcomes["a"].Outcome != land.OutcomeRejected || !errors.Is(res.Outcomes["a"].Err, errFail) {
			t.Fatalf("Outcomes[a] = %+v, want OutcomeRejected", res.Outcomes["a"])
		}
		if len(res.Ordered) != 2 || res.Ordered[0].Outcome != land.OutcomeRejected || res.Ordered[1].Outcome != land.OutcomePending {
			t.Fatalf("Ordered = %+v, want [Rejected, Pending]", res.Ordered)
		}
		// Lookup must NOT be clobbered by the duplicate index's OutcomePending.
		got, detail, err := bb.Lookup(ctx, candA)
		if err != nil || got != land.OutcomeRejected || !strings.Contains(detail, errFail.Error()) {
			t.Fatalf("Lookup(a) = (%v, %q, %v), want OutcomeRejected with %v", got, detail, err, errFail)
		}
	})

	t.Run("duplicate ID after conflict is not allowed to land", func(t *testing.T) {
		s := newSite(t, "a")
		s.pushExternalCommit("shared.txt", "base\n")
		candA1 := s.candidateFiles("a", map[string]string{"shared.txt": "from a1\n"}, "")
		// Advance trunk on shared.txt so candA1 conflicts with trunk.
		s.pushExternalCommit("shared.txt", "from trunk\n")
		// candA2 is clean on the new trunk, same task ID "a".
		candA2 := s.candidateFiles("a", map[string]string{"other.txt": "clean\n"}, "")

		res, err := land.BatchLand(ctx, s.trunk, 4, nil, []land.Candidate{candA1, candA2})
		if err != nil {
			t.Fatalf("BatchLand: %v", err)
		}
		if len(res.Landed) != 0 || len(res.Deferred) != 2 {
			t.Fatalf("landed=%d deferred=%d, want 0 landed and 2 deferred", len(res.Landed), len(res.Deferred))
		}
		if !strings.Contains(res.Ordered[1].Detail, "duplicate") {
			t.Errorf("Ordered[1] = %+v, want duplicate deferral", res.Ordered[1])
		}
	})

	t.Run("duplicate ID does not overwrite primary outcome on cancellation", func(t *testing.T) {
		s := newSite(t, "a")
		candA1 := s.candidateFiles("a", map[string]string{"a1.txt": "1\n"}, "")
		candA2 := s.candidateFiles("a", map[string]string{"a2.txt": "2\n"}, "")

		cctx, cancel := context.WithCancel(ctx)
		bb := land.NewBatchBackend(s.trunk, 4, func(vctx context.Context, _ string) error {
			cancel()
			return vctx.Err()
		})
		res, err := bb.SubmitBatch(cctx, []land.Candidate{candA1, candA2})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if res.Outcomes["a"].Candidate.Commit != candA1.Commit || strings.Contains(res.Outcomes["a"].Detail, "duplicate") {
			t.Errorf("Outcomes[a] = %+v, want primary candidate candA1 without duplicate detail", res.Outcomes["a"])
		}
	})
}

func TestBatchLandPerVerifyDeadlineBisectsHangingCulprit(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	cands := []land.Candidate{
		s.candidateFiles("a", map[string]string{"a.txt": "ok\n"}, ""),
		s.candidateFiles("b", map[string]string{"b.txt": "ok\n"}, ""),
		s.candidateFiles("c", map[string]string{"c.txt": "HANG\n"}, ""),
		s.candidateFiles("d", map[string]string{"d.txt": "ok\n"}, ""),
	}

	// Simulate VerifyFunc applying its own internal per-run timeout while
	// caller ctx remains active (ctx.Err() == nil).
	backend := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, commit string) error {
		if data, ok := s.readFileAt(commit, "c.txt"); ok && strings.Contains(data, "HANG") {
			return fmt.Errorf("test binary timed out: %w", context.DeadlineExceeded)
		}
		return nil
	})

	res, err := backend.SubmitBatch(ctx, cands)
	if err != nil {
		t.Fatalf("SubmitBatch should bisect hanging culprit instead of aborting: %v", err)
	}
	if res.Stats.LandedCount != 3 || res.Stats.RejectedCount != 1 {
		t.Fatalf("Stats = %+v, want Landed=3 Rejected=1", res.Stats)
	}
	for _, id := range []string{"a", "b", "d"} {
		if res.Outcomes[id].Outcome != land.OutcomeLanded {
			t.Errorf("outcome[%s] = %+v, want OutcomeLanded", id, res.Outcomes[id])
		}
	}
	outC := res.Outcomes["c"]
	if outC.Outcome != land.OutcomeRejected || !errors.Is(outC.Err, context.DeadlineExceeded) {
		t.Fatalf("outcome[c] = %+v, want OutcomeRejected wrapping context.DeadlineExceeded", outC)
	}
}

func TestBatchLandPairwiseInteractionTwoTasks(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b")

	// Both a and b pass alone on base, but fail when combined.
	candA := s.candidateFiles("a", map[string]string{"x.txt": "v2\n"}, "")
	candB := s.candidateFiles("b", map[string]string{"y.txt": "needs-v1\n"}, "")

	errPair := errors.New("y.txt incompatible with x.txt v2")
	res, err := land.BatchLand(ctx, s.trunk, 4, func(_ context.Context, commit string) error {
		_, hasX := s.readFileAt(commit, "x.txt")
		_, hasY := s.readFileAt(commit, "y.txt")
		if hasX && hasY {
			return errPair
		}
		return nil
	}, []land.Candidate{candA, candB})
	if err != nil {
		t.Fatalf("BatchLand: %v", err)
	}

	if res.Stats.Bisections != 1 || res.Stats.LandedCount != 1 || res.Stats.RejectedCount != 1 {
		t.Fatalf("Stats = %+v, want Bisections=1 Landed=1 Rejected=1", res.Stats)
	}
	if res.Outcomes["a"].Outcome != land.OutcomeLanded {
		t.Errorf("outcome[a] = %+v, want OutcomeLanded", res.Outcomes["a"])
	}
	if outB := res.Outcomes["b"]; outB.Outcome != land.OutcomeRejected || !errors.Is(outB.Err, errPair) {
		t.Errorf("outcome[b] = %+v, want OutcomeRejected with %v", outB, errPair)
	}
}

func TestBatchLandSingleConflictTypedErrorAndMissingOrUnrelatedSiblings(t *testing.T) {
	ctx := context.Background()

	t.Run("single conflicting Submit returns ConflictError naming trunk", func(t *testing.T) {
		s := newSite(t, "a")
		s.pushExternalCommit("shared.txt", "base\n")
		candA := s.candidateFiles("a", map[string]string{"shared.txt": "from a\n"}, "")
		s.pushExternalCommit("shared.txt", "from trunk\n")

		bb := land.NewBatchBackend(s.trunk, 4, nil)
		err := bb.Submit(ctx, candA)
		var ce *trunk.ConflictError
		if !errors.As(err, &ce) {
			t.Fatalf("Submit err = %v, want *trunk.ConflictError", err)
		}
		if !slices.Contains(ce.Files, "shared.txt") {
			t.Errorf("ConflictError.Files = %v, want shared.txt", ce.Files)
		}
		res, _ := bb.SubmitBatch(ctx, []land.Candidate{candA})
		if detail := res.Outcomes["a"].Detail; !strings.Contains(detail, "conflicts with trunk") {
			t.Errorf("detail = %q, want 'conflicts with trunk'", detail)
		}
	})

	t.Run("missing and unrelated commits defer individually without aborting healthy siblings", func(t *testing.T) {
		s := newSite(t, "a", "missing", "unrelated", "b")
		candA := s.candidate("a", "a\n")
		candB := s.candidate("b", "b\n")

		// Missing commit SHA not present in the repository.
		candMissing := land.Candidate{ID: "missing", Commit: strings.Repeat("de", 20)}

		// Unrelated orphan root commit with no common history with trunk.
		emptyTree := testutil.RunGit(t, s.dir, "mktree")
		orphan := testutil.RunGit(t, s.dir, "commit-tree", emptyTree, "-m", "unrelated root")
		candUnrelated := land.Candidate{ID: "unrelated", Commit: orphan}

		res, err := land.BatchLand(ctx, s.trunk, 4, func(_ context.Context, _ string) error { return nil },
			[]land.Candidate{candA, candMissing, candUnrelated, candB})
		if err != nil {
			t.Fatalf("BatchLand should not abort on missing/unrelated sibling: %v", err)
		}
		if res.Stats.VerifyRuns != 1 || res.Stats.LandedCount != 2 || res.Stats.DeferredCount != 2 {
			t.Fatalf("Stats = %+v, want VerifyRuns=1 Landed=2 Deferred=2", res.Stats)
		}
		if outM := res.Outcomes["missing"]; outM.Outcome != land.OutcomePending || !errors.Is(outM.Err, trunk.ErrMissing) {
			t.Errorf("outcome[missing] = %+v, want OutcomePending wrapping trunk.ErrMissing", outM)
		}
		if outU := res.Outcomes["unrelated"]; outU.Outcome != land.OutcomePending || !errors.Is(outU.Err, trunk.ErrUnrelated) {
			t.Errorf("outcome[unrelated] = %+v, want OutcomePending wrapping trunk.ErrUnrelated", outU)
		}
		if res.Outcomes["a"].Outcome != land.OutcomeLanded || res.Outcomes["b"].Outcome != land.OutcomeLanded {
			t.Errorf("healthy siblings should land: a=%+v b=%+v", res.Outcomes["a"], res.Outcomes["b"])
		}
	})
}

func TestBatchBackendConcurrentSubmitLookupStatsRace(t *testing.T) {
	ctx := context.Background()
	s := newSite(t, "a", "b", "c", "d")

	cands := []land.Candidate{
		s.candidate("a", "a\n"),
		s.candidate("b", "b\n"),
		s.candidate("c", "c\n"),
		s.candidate("d", "d\n"),
	}

	bb := land.NewBatchBackend(s.trunk, 4, func(_ context.Context, _ string) error {
		time.Sleep(5 * time.Millisecond)
		return nil
	})

	var wg sync.WaitGroup
	errs := make(chan error, len(cands))

	// Fire concurrent Submit calls while readers call Lookup and Stats.
	for _, c := range cands {
		wg.Add(1)
		go func(cand land.Candidate) {
			defer wg.Done()
			errs <- bb.Submit(ctx, cand)
		}(c)
	}
	for _, c := range cands {
		wg.Add(1)
		go func(cand land.Candidate) {
			defer wg.Done()
			_, _, _ = bb.Lookup(ctx, cand)
			_ = bb.Stats()
		}(c)
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Errorf("concurrent Submit returned error: %v", err)
		}
	}

	// All 4 disjoint candidates must have landed cleanly without PushTrunk races.
	st := s.state()
	if len(st.Closed) != 4 || len(st.Folders) != 0 {
		t.Fatalf("trunk state: open=%d closed=%d, want 0 open and 4 closed", len(st.Folders), len(st.Closed))
	}
	if stats := bb.Stats(); stats.LandedCount != 4 || stats.VerifyRuns != 4 {
		t.Fatalf("Stats = %+v, want LandedCount=4 VerifyRuns=4", stats)
	}
}
