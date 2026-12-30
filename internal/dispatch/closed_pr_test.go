package dispatch

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/trunk"
)

// closed-pr-rule: A pull request counts as closed only after two Lookups at
// least a minute apart, both started after Publish returned, and a trunk fetch
// after the second still shows the task open.
func TestClosedPRRequiresTwoLookupsOneMinuteApart(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.ClosedGap = time.Minute
	w.save()
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})
	w.serve()
	pull := w.openPull("a")
	if err := w.Server.Close(context.Background(), pull.URL); err != nil {
		t.Fatal(err)
	}
	// Multiple Lookups within less than 1 minute must NOT mark the PR closed.
	time.Sleep(4 * w.Limits.Server)
	w.later(30 * time.Second)
	time.Sleep(4 * w.Limits.Server)
	if r := w.record("a"); r.State != lifecycle.MergeReady {
		t.Fatalf("closed PR triggered too early (<1m): state=%s reason=%q", r.State, r.Reason)
	}
	// Once 1 minute has passed since the first miss, the second Lookup confirms
	// closure and the post-Lookup trunk fetch confirms the task is still open.
	w.later(35 * time.Second)
	r := w.reaches("a", lifecycle.Blocked)
	if !strings.Contains(r.Reason, pull.URL+" was closed without a merge") {
		t.Errorf("reason = %q", r.Reason)
	}
}

// closed-pr-rule: A lagging Lookup that misses a newly published PR once does
// not mark it closed when a subsequent Lookup sees it.
func TestLaggingLookupSingleMissDoesNotClosePR(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.ClosedGap = time.Minute
	w.save()
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})

	var misses atomic.Int32
	o := w.options()
	origPub := o.Publisher
	o.Publisher = func(ctx context.Context, tr *trunk.Trunk) (land.Publisher, error) {
		base, err := origPub(ctx, tr)
		if err != nil {
			return nil, err
		}
		return &hookPublisher{
			Publisher: base,
			lookup: func(ctx context.Context) (map[string]land.Published, error) {
				got, err := base.Lookup(ctx)
				if err == nil && misses.Add(1) == 1 {
					delete(got, "a") // simulate GitHub listing lag on first Lookup
				}
				return got, err
			},
		}, nil
	}
	r, err := Open(context.Background(), w.Repo, o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	w.openPull("a")
	w.until("lagging lookup ran at least twice", func() bool { return misses.Load() >= 2 })
	w.later(2 * time.Minute)
	time.Sleep(4 * w.Limits.Server)
	if rec := w.record("a"); rec.State != lifecycle.MergeReady {
		t.Fatalf("single lagging miss blocked task: state=%s reason=%q", rec.State, rec.Reason)
	}
	w.merge("a")
	w.gone("a")
}

// closed-pr-rule: A Lookup started before Publish returned does not count as
// either of the two misses.
func TestLookupStartedBeforePublishReturnedDoesNotCount(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.ClosedGap = time.Minute
	w.Limits.Server = time.Hour // drive lookAtServer explicitly
	w.save()
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})

	s, done, err := w.open().newServer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	// Seed a record whose Publish returned at t0 + 10s.
	t0 := s.Now()
	_, err = s.store.Apply("a", lifecycle.Input{Event: lifecycle.EventDispatch, Ready: true, MaxTasks: 2, Harness: "fake", Blobs: s.view.blobs("a")})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate PublishedAt in the future relative to a Lookup started at t0.
	r, err := s.store.Record("a")
	if err != nil {
		t.Fatal(err)
	}
	r.State = lifecycle.MergeReady
	r.Candidate = &lifecycle.Candidate{Commit: s.view.Commit, Base: s.view.Commit, Attempt: 1, Ref: "https://pulls.example/99", PublishedAt: t0.Add(10 * time.Second)}
	// Run lookAtServer at t0 (before PublishedAt): must NOT record a miss!
	s.looks.server.next = time.Time{}
	s.lookAtServer([]lifecycle.Record{r})
	for s.looking > 0 {
		(<-s.mail)()
	}
	if _, recorded := s.looks.missing["a"]; recorded {
		t.Fatalf("Lookup started before Publish returned recorded a miss: %+v", s.looks.missing["a"])
	}
	// Advance past PublishedAt and run first post-Publish Lookup: records 1st miss, not rejected.
	w.later(15 * time.Second)
	s.looks.server.next = time.Time{}
	s.lookAtServer([]lifecycle.Record{r})
	for s.looking > 0 {
		(<-s.mail)()
	}
	if _, recorded := s.looks.missing["a"]; !recorded || s.looks.rejected["a"] != "" {
		t.Fatalf("first post-Publish Lookup: missing=%+v rejected=%+v", s.looks.missing, s.looks.rejected)
	}
	// Advance 30s (< 1m): still not rejected.
	w.later(30 * time.Second)
	s.looks.server.next = time.Time{}
	s.lookAtServer([]lifecycle.Record{r})
	for s.looking > 0 {
		(<-s.mail)()
	}
	if s.looks.rejected["a"] != "" {
		t.Fatalf("rejected after only 30s: %+v", s.looks.rejected)
	}
	// Advance another 35s (>= 1m since first post-Publish Lookup): now rejected.
	w.later(35 * time.Second)
	s.looks.server.next = time.Time{}
	s.lookAtServer([]lifecycle.Record{r})
	for s.looking > 0 {
		(<-s.mail)()
	}
	if s.looks.rejected["a"] != r.Candidate.Commit {
		t.Fatalf("not rejected after 2 post-Publish Lookups >=1m apart: rejected=%+v", s.looks.rejected)
	}
}

// closed-pr-rule: If the PR is merged before the second Lookup, the trunk fetch
// after the second Lookup shows the task closed as Done, never Blocked.
func TestMergeBeforeSecondLookupClosesAsDoneNotBlocked(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.ClosedGap = time.Minute
	w.save()
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})

	var mu sync.Mutex
	hide := true
	var lookupCount atomic.Int32
	o := w.options()
	origPub := o.Publisher
	o.Publisher = func(ctx context.Context, tr *trunk.Trunk) (land.Publisher, error) {
		base, err := origPub(ctx, tr)
		if err != nil {
			return nil, err
		}
		return &hookPublisher{
			Publisher: base,
			lookup: func(ctx context.Context) (map[string]land.Published, error) {
				got, err := base.Lookup(ctx)
				lookupCount.Add(1)
				mu.Lock()
				shouldHide := hide
				mu.Unlock()
				if err == nil && shouldHide {
					delete(got, "a")
				}
				return got, err
			},
		}, nil
	}
	r, err := Open(context.Background(), w.Repo, o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	pull := w.openPull("a")
	// Wait for the first Lookup (which hides "a") to record the first miss.
	w.until("first miss recorded", func() bool { return lookupCount.Load() >= 1 })
	time.Sleep(3 * w.Limits.Server)
	// Merge the PR before the second Lookup >= 1m later.
	if err := w.Server.Merge(pull.URL); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	hide = false
	mu.Unlock()
	w.later(time.Minute + 5*time.Second)
	w.gone("a")
	if rows := w.rows("a"); strings.Contains(strings.Join(rows, ","), "publish_failed") {
		t.Errorf("merged task fired publish_failed: %v", rows)
	}
}

// closed-pr-rule: Every repeated Publish (including retries after "no answer")
// fetches trunk directly before calling Publish, so a task merged meanwhile is
// never published again.
func TestRetryPublishAfterNoAnswerFetchesTrunkFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.Limits.Retry = time.Minute
	w.Limits.Server = time.Hour // prevent background lookAtServer from fetching trunk
	w.save()
	w.play("a", w.builds("a"))
	w.add(plan{id: "a"})

	var publishCalls atomic.Int32
	o := w.options()
	origPub := o.Publisher
	o.Publisher = func(ctx context.Context, tr *trunk.Trunk) (land.Publisher, error) {
		base, err := origPub(ctx, tr)
		if err != nil {
			return nil, err
		}
		return &hookPublisher{
			Publisher: base,
			publish: func(ctx context.Context, c land.Candidate) (string, error) {
				publishCalls.Add(1)
				return base.Publish(ctx, c)
			},
		}, nil
	}
	if err := w.Server.SetDown(true); err != nil {
		t.Fatal(err)
	}
	r, err := Open(context.Background(), w.Repo, o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	// First Publish fails with "no answer".
	w.when("a", "recorded first failed publish try", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Counts.Publishes == 1
	})
	if got := publishCalls.Load(); got != 1 {
		t.Fatalf("publishCalls = %d, want 1", got)
	}
	// Cancel the task on trunk remotely while the server is still down, then
	// bring the server back and advance past Retry so Publish retries directly.
	if _, err := w.open().Cancel(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if err := w.Server.SetDown(false); err != nil {
		t.Fatal(err)
	}
	w.later(w.Limits.Retry + time.Second)
	// Repeated Publish must fetch trunk first, see "a" is closed, and NOT call Publish again!
	w.when("a", "closes without re-publishing", func(r lifecycle.Record) bool {
		return r.State == lifecycle.Cancelled
	})
	if got := publishCalls.Load(); got != 1 {
		t.Errorf("repeated Publish called Publisher.Publish %d times after task closed on trunk, want 1", got)
	}
}

// closed-pr-rule (crash test): After an interrupted Publish, the next serve
// always calls Publish again (idempotent) rather than assuming reuse from
// Lookup, ensuring stale PR title/body from an earlier attempt are updated.
func TestInterruptedPublishAlwaysCallsPublishAgain(t *testing.T) {
	t.Parallel()
	w := crashWorld(t)
	first, second := w.turns("a")
	w.playStory("a", first, second)
	w.add(plan{id: "a"})

	// Kill serve right after the second Publish call returns, before Published
	// is written to the store.
	p := w.spawn("after publish: publish the candidate #2")
	w.openPull("a")
	w.reply("a", lifecycle.Reply{Text: correction})
	if !p.reached() {
		t.Fatal("serve never reached second publish")
	}
	p.kill()

	// Replace the marked body with Attempt 1's stale text to simulate an
	// interrupted Publish that pushed the branch before updating the PR text.
	pulls := w.pulls("a")
	openPR := pulls[len(pulls)-1]
	staleBody := strings.ReplaceAll(openPR.Body, "part 2", "stale part 1")
	if _, err := w.Server.Edit(context.Background(), openPR.URL, openPR.Title, staleBody); err != nil {
		t.Fatal(err)
	}

	// Restart serve: it must call Publish again (not reuse via Lookup) and
	// bring the PR text up to date with Attempt 2's report ("part 2").
	w.spawn("")
	w.when("a", "publishes attempt 2", func(r lifecycle.Record) bool {
		return r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != "" && len(r.Undelivered()) == 0
	})
	updated := w.openPull("a")
	if !strings.Contains(updated.Body, "part 2") {
		t.Errorf("PR body was not updated by repeated Publish after crash:\n%s", updated.Body)
	}
	w.merge("a")
	w.gone("a")
}

type hookPublisher struct {
	land.Publisher
	publish func(context.Context, land.Candidate) (string, error)
	lookup  func(context.Context) (map[string]land.Published, error)
}

func (h *hookPublisher) Publish(ctx context.Context, c land.Candidate) (string, error) {
	if h.publish != nil {
		return h.publish(ctx, c)
	}
	return h.Publisher.Publish(ctx, c)
}

func (h *hookPublisher) Lookup(ctx context.Context) (map[string]land.Published, error) {
	if h.lookup != nil {
		return h.lookup(ctx)
	}
	return h.Publisher.Lookup(ctx)
}
