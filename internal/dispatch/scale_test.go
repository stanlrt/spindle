package dispatch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/big"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/land/landtest"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/trunk"
)

const (
	scaleHarnessName  = "scale"
	scalePollInterval = 15 * time.Second
	scaleLandDuration = 30 * time.Second
	scaleConflictDur  = 60 * time.Second
	// Both Spindle's lease and Plain's hang watchdog use the exact same 15m
	// virtual timeout for an apples-to-apples comparison.
	scaleLeaseDur     = 15 * time.Minute
	scalePlainTimeout = scaleLeaseDur
)

type scaleFault int

const (
	faultNone scaleFault = iota
	faultDie
	faultHang
	faultDoubleClaim
)

type scaleTask struct {
	ID      string
	Layer   int
	Needs   []string
	Hotspot string
	WorkDur time.Duration
	Fault   scaleFault
}

type scaleGraph struct {
	Seed        int64
	Slots       int
	LandDur     time.Duration
	ConflictDur time.Duration
	WithFaults  bool
	Tasks       []scaleTask
	Hotspots    []string
	ByID        map[string]scaleTask
}

type scaleMetrics struct {
	System              string
	Tasks               int
	Slots               int
	Faults              bool
	Seed                int64
	IdealMakespan       time.Duration
	WallTime            time.Duration
	MakespanRatio       float64
	RealElapsed         time.Duration
	LandedTasks         int
	MissingStarts       int
	TotalStarts         int
	DoubleStarts        int
	ConcurrentWriters   int
	MergeCollisions     int
	LostWorkEvents      int
	StrandedTasks       int
	WorkerBusyTime      time.Duration
	WorkerIdlePct       float64
	ReadyWaitTotal      time.Duration
	LandQueueWaitTotal  time.Duration
	LandQueueWaitAvg    time.Duration
	LandQueueWaitMax    time.Duration
	LandBusyTime        time.Duration
	LandUtilizationPct  float64
	LandThroughputPerHr float64
	RecoveryAfterKill   bool
}

// generateScaleGraph builds a deterministic layered DAG with hotspot files and
// optional injected faults (dies, hangs, double claims).
func generateScaleGraph(seed int64, numTasks, slots int, withFaults bool) scaleGraph {
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15))
	numHotspots := max(2, min(8, numTasks/15))
	hotspots := make([]string, numHotspots)
	for i := range hotspots {
		hotspots[i] = fmt.Sprintf("shared/hot_%02d.txt", i)
	}

	numLayers := 4
	switch {
	case numTasks >= 150:
		numLayers = 8
	case numTasks >= 40:
		numLayers = 6
	}
	rootCount := min(numTasks, max(slots, numTasks/5))
	byLayer := make([][]string, numLayers)
	tasks := make([]scaleTask, 0, numTasks)
	byID := make(map[string]scaleTask, numTasks)

	for i := range numTasks {
		id := fmt.Sprintf("t%03d", i+1)
		layer := 0
		if i >= rootCount {
			rem := numTasks - rootCount
			idx := i - rootCount
			layer = 1 + (idx*(numLayers-1))/max(1, rem)
			if layer >= numLayers {
				layer = numLayers - 1
			}
		}
		var needs []string
		if layer > 0 {
			prev := byLayer[layer-1]
			deg := 1 + rng.IntN(min(3, len(prev)))
			perm := rng.Perm(len(prev))
			for j := range deg {
				needs = append(needs, prev[perm[j]])
			}
			// Occasionally add a skip-layer dependency for realistic DAG fan-in.
			if layer >= 2 && rng.IntN(4) == 0 {
				earlier := byLayer[layer-2]
				cand := earlier[rng.IntN(len(earlier))]
				if !slices.Contains(needs, cand) {
					needs = append(needs, cand)
				}
			}
			slices.Sort(needs)
		}
		hotspot := ""
		if rng.IntN(100) < 40 {
			hotspot = hotspots[rng.IntN(len(hotspots))]
		}
		// Work time in [3m, 9m], mean ~6m.
		workSec := 180 + rng.IntN(361)
		t := scaleTask{
			ID:      id,
			Layer:   layer,
			Needs:   needs,
			Hotspot: hotspot,
			WorkDur: time.Duration(workSec) * time.Second,
		}
		tasks = append(tasks, t)
		byLayer[layer] = append(byLayer[layer], id)
	}

	if withFaults {
		perm := rng.Perm(numTasks)
		nDie := max(1, (numTasks*8)/100)
		nHang := max(1, (numTasks*6)/100)
		nDouble := max(1, (numTasks*6)/100)
		pos := 0
		for j := 0; j < nDie && pos < len(perm); j, pos = j+1, pos+1 {
			tasks[perm[pos]].Fault = faultDie
		}
		for j := 0; j < nHang && pos < len(perm); j, pos = j+1, pos+1 {
			tasks[perm[pos]].Fault = faultHang
		}
		for j := 0; j < nDouble && pos < len(perm); j, pos = j+1, pos+1 {
			tasks[perm[pos]].Fault = faultDoubleClaim
		}
	}

	for _, t := range tasks {
		byID[t.ID] = t
	}
	return scaleGraph{
		Seed:        seed,
		Slots:       slots,
		LandDur:     scaleLandDuration,
		ConflictDur: scaleConflictDur,
		WithFaults:  withFaults,
		Tasks:       tasks,
		Hotspots:    hotspots,
		ByID:        byID,
	}
}

// computeIdealMakespan simulates an ideal oracle scheduler (critical-path list
// scheduling, zero polling lag, zero faults, zero conflict rework, bounded by
// DAG dependencies, Slots builders, and serial LandDur).
func computeIdealMakespan(g scaleGraph) time.Duration {
	dependents := make(map[string][]string, len(g.Tasks))
	remNeeds := make(map[string]int, len(g.Tasks))
	for _, t := range g.Tasks {
		remNeeds[t.ID] = len(t.Needs)
		for _, dep := range t.Needs {
			dependents[dep] = append(dependents[dep], t.ID)
		}
	}
	// Compute critical path length to sink for priority.
	cp := make(map[string]time.Duration, len(g.Tasks))
	var calcCP func(string) time.Duration
	calcCP = func(id string) time.Duration {
		if d, ok := cp[id]; ok {
			return d
		}
		best := time.Duration(0)
		for _, dep := range dependents[id] {
			if c := calcCP(dep); c > best {
				best = c
			}
		}
		cp[id] = g.ByID[id].WorkDur + g.LandDur + best
		return cp[id]
	}
	for _, t := range g.Tasks {
		calcCP(t.ID)
	}

	var ready []string
	for _, t := range g.Tasks {
		if remNeeds[t.ID] == 0 {
			ready = append(ready, t.ID)
		}
	}
	sortReady := func() {
		slices.SortFunc(ready, func(a, b string) int {
			if c := cmp.Compare(cp[b], cp[a]); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
	}

	type buildEv struct {
		id  string
		end time.Time
	}
	var building []buildEv
	var landQ []string
	landFree := true
	var landEnd time.Time
	var landID string

	t0 := time.Unix(0, 0)
	now := t0
	landed := 0

	for landed < len(g.Tasks) {
		sortReady()
		for len(building) < g.Slots && len(ready) > 0 {
			id := ready[0]
			ready = ready[1:]
			building = append(building, buildEv{id: id, end: now.Add(g.ByID[id].WorkDur)})
		}
		if landFree && len(landQ) > 0 {
			landID = landQ[0]
			landQ = landQ[1:]
			landFree = false
			landEnd = now.Add(g.LandDur)
		}

		// Find next event time.
		var next time.Time
		hasNext := false
		for _, b := range building {
			if !hasNext || b.end.Before(next) {
				next, hasNext = b.end, true
			}
		}
		if !landFree && (!hasNext || landEnd.Before(next)) {
			next, hasNext = landEnd, true
		}
		if !hasNext {
			break
		}
		now = next

		// Complete builds finishing at now.
		kept := building[:0]
		for _, b := range building {
			if !b.end.After(now) {
				landQ = append(landQ, b.id)
			} else {
				kept = append(kept, b)
			}
		}
		building = kept

		// Complete landing finishing at now.
		if !landFree && !landEnd.After(now) {
			landed++
			landFree = true
			for _, dep := range dependents[landID] {
				remNeeds[dep]--
				if remNeeds[dep] == 0 {
					ready = append(ready, dep)
				}
			}
		}
	}
	return now.Sub(t0)
}

// scaleClock is a thread-safe discrete-event virtual clock. It starts 24h in
// the future relative to real time so OS file mtimes never falsely renew a hung
// session's lease during Dispatch's lookAtFiles check.
type scaleClock struct {
	mu      sync.Mutex
	start   time.Time
	now     time.Time
	waiters []*clockWaiter
}

type clockWaiter struct {
	until  time.Time
	ch     chan struct{}
	onWake *atomic.Int64 // incremented atomically before ch is closed in AdvanceTo
}

func newScaleClock() *scaleClock {
	t0 := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	return &scaleClock{start: t0, now: t0}
}

func (c *scaleClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *scaleClock) Elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.Sub(c.start)
}

// WaitUntil blocks until the virtual clock reaches target or ctx is cancelled.
// If busyIO is non-nil, the caller MUST hold 1 unit of busyIO on entry:
//   - WaitUntil atomically releases that unit under c.mu when parking;
//   - AdvanceTo atomically re-acquires 1 unit BEFORE waking the waiter, so the
//     clock driver never observes busyIO==0 before the woken goroutine runs;
//   - On return: if ok==true, the caller owns 1 unit of busyIO; if ok==false
//     (cancelled), WaitUntil has already released any re-acquired unit so the
//     caller owns 0 units of busyIO.
func (c *scaleClock) WaitUntil(ctx context.Context, target time.Time, busyIO *atomic.Int64) bool {
	c.mu.Lock()
	if !c.now.Before(target) {
		c.mu.Unlock()
		return true
	}
	w := &clockWaiter{until: target, ch: make(chan struct{}), onWake: busyIO}
	c.waiters = append(c.waiters, w)
	if busyIO != nil {
		busyIO.Add(-1)
	}
	c.mu.Unlock()

	select {
	case <-w.ch:
		return true
	case <-ctx.Done():
		c.mu.Lock()
		stillWaiting := slices.Contains(c.waiters, w)
		if stillWaiting {
			c.waiters = slices.DeleteFunc(c.waiters, func(x *clockWaiter) bool { return x == w })
		}
		c.mu.Unlock()
		if !stillWaiting && busyIO != nil {
			// AdvanceTo already incremented busyIO and closed w.ch before ctx.Done won.
			busyIO.Add(-1)
		}
		return false
	}
}

func (c *scaleClock) NextDeadline() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var earliest time.Time
	ok := false
	for _, w := range c.waiters {
		if !ok || w.until.Before(earliest) {
			earliest, ok = w.until, true
		}
	}
	return earliest, ok
}

func (c *scaleClock) AdvanceTo(target time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if target.After(c.now) {
		c.now = target
	}
	kept := c.waiters[:0]
	for _, w := range c.waiters {
		if !c.now.Before(w.until) {
			if w.onWake != nil {
				w.onWake.Add(1)
			}
			close(w.ch)
		} else {
			kept = append(kept, w)
		}
	}
	c.waiters = kept
}

// slotTracker records virtual-time slot occupancy changes so we can compute
// exact ready-wait idle time and capped productive slot busy time.
type slotEvent struct {
	at    time.Time
	delta int
}

type slotTracker struct {
	mu     sync.Mutex
	slots  int
	events []slotEvent
}

func newSlotTracker(slots int) *slotTracker {
	return &slotTracker{slots: slots}
}

func (st *slotTracker) Record(at time.Time, delta int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.events = append(st.events, slotEvent{at: at, delta: delta})
}

func (st *slotTracker) sortedEvents() []slotEvent {
	st.mu.Lock()
	evs := slices.Clone(st.events)
	st.mu.Unlock()
	slices.SortStableFunc(evs, func(a, b slotEvent) int {
		if a.at.Before(b.at) {
			return -1
		}
		if a.at.After(b.at) {
			return 1
		}
		return 0
	})
	return evs
}

// ReadyWait computes virtual time in [from, to] where activeSlots < st.slots.
func (st *slotTracker) ReadyWait(from, to time.Time) time.Duration {
	if !to.After(from) {
		return 0
	}
	evs := st.sortedEvents()
	active := 0
	cursor := from
	var wait time.Duration
	for _, ev := range evs {
		if !ev.at.After(from) {
			active += ev.delta
			continue
		}
		if !ev.at.Before(to) {
			break
		}
		if active < st.slots {
			wait += ev.at.Sub(cursor)
		}
		active += ev.delta
		cursor = ev.at
	}
	if active < st.slots && to.After(cursor) {
		wait += to.Sub(cursor)
	}
	return wait
}

// CappedBusy integrates min(activeSlots, st.slots) over [from, to] so excess
// duplicate workers never inflate productive utilization beyond slot capacity.
func (st *slotTracker) CappedBusy(from, to time.Time) time.Duration {
	if !to.After(from) {
		return 0
	}
	evs := st.sortedEvents()
	active := 0
	cursor := from
	var busy time.Duration
	addSpan := func(dt time.Duration, n int) {
		if dt <= 0 || n <= 0 {
			return
		}
		busy += time.Duration(min(n, st.slots)) * dt
	}
	for _, ev := range evs {
		if !ev.at.After(from) {
			active += ev.delta
			continue
		}
		if !ev.at.Before(to) {
			break
		}
		addSpan(ev.at.Sub(cursor), active)
		active += ev.delta
		cursor = ev.at
	}
	addSpan(to.Sub(cursor), active)
	return busy
}

func scaleRunGit(tb testing.TB, dir string, args ...string) string {
	tb.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		tb.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func scaleGitErr(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func scaleWriteFile(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func scaleHotspotContent(hotspot, taskID string, resolved bool) string {
	suffix := ""
	if resolved {
		suffix = " (merged)"
	}
	return fmt.Sprintf("# hotspot %s\nversion = %s%s\nlast = %s\n", hotspot, taskID, suffix, taskID)
}

func scaleTaskWork(ctx context.Context, worktree string, t scaleTask) error {
	own := filepath.Join(worktree, "pkg", t.ID+".txt")
	if err := scaleWriteFile(own, "work for "+t.ID+"\n"); err != nil {
		return err
	}
	addArgs := []string{"add", "--", filepath.Join("pkg", t.ID+".txt")}
	if t.Hotspot != "" {
		hp := filepath.Join(worktree, t.Hotspot)
		if err := scaleWriteFile(hp, scaleHotspotContent(t.Hotspot, t.ID, false)); err != nil {
			return err
		}
		addArgs = append(addArgs, t.Hotspot)
	}
	if _, err := scaleGitErr(ctx, worktree, addArgs...); err != nil {
		return err
	}
	if _, err := scaleGitErr(ctx, worktree, "diff", "--cached", "--quiet"); err == nil {
		return nil
	}
	_, err := scaleGitErr(ctx, worktree, "-c", "commit.gpgSign=false", "commit", "-q", "-m", "implement "+t.ID)
	return err
}

func scaleResolveMerge(ctx context.Context, fetchMu *sync.Mutex, worktree string, t scaleTask) error {
	fetchMu.Lock()
	_, fetchErr := scaleGitErr(ctx, worktree, "fetch", "-q", "origin", "main")
	fetchMu.Unlock()
	if fetchErr != nil {
		return fetchErr
	}
	_, mergeErr := scaleGitErr(ctx, worktree, "-c", "commit.gpgSign=false", "merge", "-q", "--no-edit", "origin/main")
	if mergeErr == nil {
		return nil
	}
	// Resolve hotspot conflict if present.
	if t.Hotspot != "" {
		hp := filepath.Join(worktree, t.Hotspot)
		if err := scaleWriteFile(hp, scaleHotspotContent(t.Hotspot, t.ID, true)); err != nil {
			return err
		}
		if _, err := scaleGitErr(ctx, worktree, "add", "--", t.Hotspot); err != nil {
			return err
		}
	}
	// Also resolve any other conflicted paths cleanly.
	if out, err := scaleGitErr(ctx, worktree, "diff", "--name-only", "--diff-filter=U"); err == nil && out != "" {
		for _, f := range strings.Split(out, "\n") {
			f = strings.TrimSpace(f)
			if f == "" {
				continue
			}
			_, _ = scaleGitErr(ctx, worktree, "checkout", "--ours", "--", f)
			_, _ = scaleGitErr(ctx, worktree, "add", "--", f)
		}
	}
	_, err := scaleGitErr(ctx, worktree, "-c", "commit.gpgSign=false", "commit", "-q", "--no-edit")
	return err
}

// scaleHarness is an in-process session.Harness driven by scaleClock that runs
// real git commits and calls Repo.SessionStart, Repo.Finish, and Repo.Stop
// directly without spawning per-step test subprocesses.
type scaleHarness struct {
	graph      scaleGraph
	clock      *scaleClock
	optsFn     func() Options
	slotTrack  *slotTracker
	buildTrack *slotTracker
	busyIO     atomic.Int64
	fetchMu    sync.Mutex

	mu                sync.Mutex
	nextID            int
	sessions          map[string]*scaleSess
	livePerTask       map[string]int
	attempts          map[string]int
	firstStart        map[string]time.Time
	totalStarts       int
	doubleStarts      int
	concurrentWriters int
	mergeCollisions   int
	lostWork          int
	fatalErr          error
	wg                sync.WaitGroup
}

type scaleSess struct {
	ref    session.Ref
	taskID string
	dir    string
	state  session.State
	cancel context.CancelFunc
	done   chan struct{}
}

type scaleHookPayload struct {
	SessionID string `json:"session_id"`
	Source    string `json:"source"`
	Dir       string `json:"dir"`
}

func newScaleHarness(g scaleGraph, clock *scaleClock, slotTrack, buildTrack *slotTracker) *scaleHarness {
	return &scaleHarness{
		graph:       g,
		clock:       clock,
		slotTrack:   slotTrack,
		buildTrack:  buildTrack,
		sessions:    map[string]*scaleSess{},
		livePerTask: map[string]int{},
		attempts:    map[string]int{},
		firstStart:  map[string]time.Time{},
	}
}

func (h *scaleHarness) Preflight(_ context.Context, _ string) error { return nil }

func (h *scaleHarness) OpenCommand(r session.Ref) string { return "scale open " + r.ID }

func (h *scaleHarness) SessionID(getenv func(string) string) string {
	return getenv("SPINDLE_SCALE_SESSION")
}

func (h *scaleHarness) DecodeHook(_ string, payload []byte) (session.HookInput, error) {
	var p scaleHookPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return session.HookInput{}, err
	}
	return session.HookInput{SessionID: p.SessionID, Source: p.Source, Dir: p.Dir}, nil
}

func (h *scaleHarness) Start(_ context.Context, l session.Launch) (session.Ref, error) {
	taskID := filepath.Base(l.Dir)
	return h.launch(taskID, l.Dir, l.Prompt, false)
}

func (h *scaleHarness) Send(_ context.Context, r session.Ref, text string) (session.Ref, error) {
	taskID := filepath.Base(r.Dir)
	return h.launch(taskID, r.Dir, text, true)
}

func (h *scaleHarness) launch(taskID, dir, text string, resumed bool) (session.Ref, error) {
	h.mu.Lock()
	h.nextID++
	id := fmt.Sprintf("s-%04d", h.nextID)
	ref := session.Ref{Harness: scaleHarnessName, ID: id, Dir: dir}
	ctx, cancel := context.WithCancel(context.Background())
	s := &scaleSess{ref: ref, taskID: taskID, dir: dir, state: session.Working, cancel: cancel, done: make(chan struct{})}
	h.sessions[id] = s
	h.totalStarts++
	h.attempts[taskID]++
	attempt := h.attempts[taskID]
	if _, seen := h.firstStart[taskID]; !seen {
		h.firstStart[taskID] = h.clock.Now()
	}
	h.livePerTask[taskID]++
	isDouble := h.livePerTask[taskID] > 1
	if isDouble {
		h.doubleStarts++
		h.concurrentWriters++
		h.lostWork++
	}
	h.mu.Unlock()

	now := h.clock.Now()
	h.slotTrack.Record(now, +1)
	if !isDouble {
		h.buildTrack.Record(now, +1)
	}
	h.busyIO.Add(1)
	h.wg.Add(1)
	go h.runSession(ctx, s, text, attempt, resumed, isDouble)
	return ref, nil
}

func (h *scaleHarness) Find(_ context.Context, dir string) ([]session.Ref, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []session.Ref
	for _, s := range h.sessions {
		if s.state != session.Ended && samePath(s.dir, dir) {
			out = append(out, s.ref)
		}
	}
	return out, nil
}

func (h *scaleHarness) Observe(_ context.Context, refs []session.Ref) (map[session.Ref]session.Observation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[session.Ref]session.Observation, len(refs))
	for _, r := range refs {
		if s, ok := h.sessions[r.ID]; ok {
			out[r] = session.Observation{State: s.state}
		} else {
			out[r] = session.Observation{State: session.Missing}
		}
	}
	return out, nil
}

func (h *scaleHarness) Stop(_ context.Context, r session.Ref) error {
	h.mu.Lock()
	s, ok := h.sessions[r.ID]
	if !ok {
		h.mu.Unlock()
		return nil
	}
	cancel := s.cancel
	done := s.done
	h.mu.Unlock()

	cancel()
	<-done
	return nil
}

// StopAll cancels every live session and waits for all session goroutines to
// exit. Safe to call during teardown after tb.Fatalf.
func (h *scaleHarness) StopAll() {
	h.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(h.sessions))
	for _, s := range h.sessions {
		cancels = append(cancels, s.cancel)
	}
	h.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	h.wg.Wait()
}

func (h *scaleHarness) ActiveCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, s := range h.sessions {
		if s.state != session.Ended {
			n++
		}
	}
	return n
}

func (h *scaleHarness) recordFatal(err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	if h.fatalErr == nil {
		h.fatalErr = err
	}
	h.mu.Unlock()
}

func (h *scaleHarness) FatalErr() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fatalErr
}

// NeedsSessionPoll reports whether any Building record has an Ended session
// without a claim file on disk, so Serve needs a Poll tick to observe the loss.
func (h *scaleHarness) NeedsSessionPoll(recs []lifecycle.Record) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range recs {
		if r.State != lifecycle.Building || r.Session.ID == "" {
			continue
		}
		if s, ok := h.sessions[r.Session.ID]; ok && s.state == session.Ended {
			if r.Worktree == "" {
				return true
			}
			if _, err := os.Stat(inWorkspace(r.Worktree, claimFile)); errors.Is(err, os.ErrNotExist) {
				return true
			}
		}
	}
	return false
}

const maxTransientFinishRetries = 40

func (h *scaleHarness) runSession(ctx context.Context, s *scaleSess, text string, attempt int, resumed, isDouble bool) {
	startT := h.clock.Now()
	ioHeld := true
	releaseIO := func() {
		if ioHeld {
			ioHeld = false
			h.busyIO.Add(-1)
		}
	}
	defer func() {
		releaseIO()
		endT := h.clock.Now()
		h.slotTrack.Record(endT, -1)
		if !isDouble {
			h.buildTrack.Record(endT, -1)
		}
		h.mu.Lock()
		s.state = session.Ended
		h.livePerTask[s.taskID]--
		h.mu.Unlock()
		close(s.done)
		h.wg.Done()
	}()

	taskSpec := h.graph.ByID[s.taskID]
	repo, err := Open(ctx, s.dir, h.optsFn())
	if err != nil {
		if ctx.Err() == nil {
			h.recordFatal(fmt.Errorf("scaleHarness open %s: %w", s.taskID, err))
		}
		return
	}

	// Emit SessionStart hook proof immediately.
	src := "startup"
	if resumed {
		src = "resume"
	}
	payload, _ := json.Marshal(scaleHookPayload{SessionID: s.ref.ID, Source: src, Dir: s.dir})
	_, _ = repo.SessionStart(ctx, payload)

	// If a fresh (non-resumed) retry discarded a prior partial artifact, count
	// it dynamically as lost work (symmetric with Plain's crash restart).
	partialPath := filepath.Join(s.dir, "pkg", s.taskID+".partial")
	if !resumed && attempt > 1 {
		if _, statErr := os.Stat(partialPath); statErr == nil {
			h.mu.Lock()
			h.lostWork++
			h.mu.Unlock()
		}
	}

	// Determine work behavior for this attempt.
	isConflictFix := strings.Contains(text, "git merge")
	workDur := taskSpec.WorkDur
	if isConflictFix {
		workDur = h.graph.ConflictDur
	} else if resumed && taskSpec.Fault == faultDie {
		// Partial progress from attempt 1 is preserved in the worktree.
		if _, statErr := os.Stat(partialPath); statErr == nil {
			workDur = taskSpec.WorkDur - taskSpec.WorkDur/2
		} else {
			h.mu.Lock()
			h.lostWork++
			h.mu.Unlock()
		}
	}

	// Handle FaultHang on attempt 1: hang silently until stopped by lease expiry.
	// No work is produced before the hang, so neither system charges lostWork.
	if attempt == 1 && taskSpec.Fault == faultHang && !isConflictFix {
		releaseIO()
		<-ctx.Done()
		return
	}

	// Handle FaultDie on attempt 1: do half the work, save partial state, crash.
	if attempt == 1 && taskSpec.Fault == faultDie && !isConflictFix {
		half := taskSpec.WorkDur / 2
		if !h.clock.WaitUntil(ctx, startT.Add(half), &h.busyIO) {
			ioHeld = false
			return
		}
		_ = scaleWriteFile(partialPath, "partial work\n")
		return
	}

	// Normal build / resume / conflict-resolution wait in virtual time.
	if !h.clock.WaitUntil(ctx, startT.Add(workDur), &h.busyIO) {
		ioHeld = false
		return
	}

	// Clean up any partial file left by an earlier crash before committing.
	_ = os.Remove(partialPath)

	if isConflictFix {
		if err := scaleResolveMerge(ctx, &h.fetchMu, s.dir, taskSpec); err != nil {
			if ctx.Err() == nil {
				h.recordFatal(fmt.Errorf("scaleHarness resolve %s: %w", s.taskID, err))
			}
			return
		}
	} else {
		if err := scaleTaskWork(ctx, s.dir, taskSpec); err != nil {
			if ctx.Err() == nil {
				h.recordFatal(fmt.Errorf("scaleHarness work %s: %w", s.taskID, err))
			}
			return
		}
	}

	repPath := filepath.Join(s.dir, reportFile)
	if err := scaleWriteFile(repPath, report("completed "+s.taskID)); err != nil {
		if ctx.Err() == nil {
			h.recordFatal(fmt.Errorf("scaleHarness write report %s: %w", s.taskID, err))
		}
		return
	}
	getenv := func(k string) string {
		if k == "SPINDLE_SCALE_SESSION" {
			return s.ref.ID
		}
		return os.Getenv(k)
	}

	// Claim finish with bounded retries on known transient errors only.
	transientRetries := 0
	for ctx.Err() == nil {
		err := repo.Finish(ctx, getenv, repPath)
		if err == nil {
			break
		}
		msg := err.Error()
		switch {
		case strings.Contains(msg, "does not know this session yet"), strings.Contains(msg, "lock"):
			transientRetries++
			if transientRetries > maxTransientFinishRetries {
				h.recordFatal(fmt.Errorf("scaleHarness finish %s exceeded transient retries: %w", s.taskID, err))
				return
			}
			time.Sleep(5 * time.Millisecond)
		case strings.Contains(msg, "conflicts with trunk"):
			h.mu.Lock()
			h.mergeCollisions++
			h.mu.Unlock()
			if !h.clock.WaitUntil(ctx, h.clock.Now().Add(h.graph.ConflictDur), &h.busyIO) {
				ioHeld = false
				return
			}
			if err := scaleResolveMerge(ctx, &h.fetchMu, s.dir, taskSpec); err != nil {
				if ctx.Err() == nil {
					h.recordFatal(fmt.Errorf("scaleHarness conflict resolve %s: %w", s.taskID, err))
				}
				return
			}
		case strings.Contains(msg, "closed on trunk"), strings.Contains(msg, "has taken over this task"):
			return
		default:
			h.recordFatal(fmt.Errorf("scaleHarness unexpected finish error on %s: %w", s.taskID, err))
			return
		}
	}

	// FaultDoubleClaim: emit a second claim attempt right after the first.
	if attempt == 1 && taskSpec.Fault == faultDoubleClaim && !isConflictFix {
		_ = repo.Finish(ctx, getenv, repPath)
	}

	stopPayload, _ := json.Marshal(scaleHookPayload{SessionID: s.ref.ID, Dir: s.dir})
	_, _ = repo.Stop(ctx, stopPayload)
}

// scalePublisher wraps land.Publisher to stamp exact PR publish virtual time
// into scaleLander as soon as Publish returns, before the previous land finishes.
type scalePublisher struct {
	inner  land.Publisher
	lander *scaleLander
}

func (p scalePublisher) Publish(ctx context.Context, c land.Candidate) (string, error) {
	ref, err := p.inner.Publish(ctx, c)
	if err == nil && ref != "" {
		p.lander.NotePublished(ref)
	}
	return ref, err
}

func (p scalePublisher) Withdraw(ctx context.Context, id string) error {
	return p.inner.Withdraw(ctx, id)
}

func (p scalePublisher) Lookup(ctx context.Context) (map[string]land.Published, error) {
	return p.inner.Lookup(ctx)
}

// scaleLander simulates a serial landing queue (CI check + merge onto trunk)
// for Spindle pull requests on landtest.Server.
type scaleLander struct {
	server  landtest.Server
	clock   *scaleClock
	landDur time.Duration

	busyIO atomic.Int64

	mu             sync.Mutex
	enqueuedAt     map[string]time.Time
	publishedOrder []string
	conflictedHead map[string]string
	landedAt       map[string]time.Time
	landing        bool
	collisions     int
	waitTotal      time.Duration
	waitMax        time.Duration
	busyTotal      time.Duration
	wg             sync.WaitGroup
}

func newScaleLander(server landtest.Server, clock *scaleClock, landDur time.Duration) *scaleLander {
	return &scaleLander{
		server:         server,
		clock:          clock,
		landDur:        landDur,
		enqueuedAt:     map[string]time.Time{},
		conflictedHead: map[string]string{},
		landedAt:       map[string]time.Time{},
	}
}

// NotePublished records the exact virtual time a PR became ready to land.
func (l *scaleLander) NotePublished(url string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock.Now()
	// Reset enqueue time on initial publish or conflict republish.
	delete(l.conflictedHead, url)
	l.enqueuedAt[url] = now
	if !slices.Contains(l.publishedOrder, url) {
		l.publishedOrder = append(l.publishedOrder, url)
	}
}

func (l *scaleLander) Start(ctx context.Context) {
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		for ctx.Err() == nil {
			pr, ok := l.claimNextPR()
			if !ok {
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Millisecond):
				}
				continue
			}

			// claimNextPR acquired 1 unit of l.busyIO and set l.landing = true.
			l.mu.Lock()
			enq, hasEnq := l.enqueuedAt[pr.URL]
			now := l.clock.Now()
			if !hasEnq {
				enq = now
			}
			wait := max(0, now.Sub(enq))
			l.waitTotal += wait
			if wait > l.waitMax {
				l.waitMax = wait
			}
			l.mu.Unlock()

			if !l.clock.WaitUntil(ctx, now.Add(l.landDur), &l.busyIO) {
				l.mu.Lock()
				l.landing = false
				l.mu.Unlock()
				return
			}

			// WaitUntil re-acquired l.busyIO before waking us.
			err := l.server.Merge(pr.URL)

			l.mu.Lock()
			l.landing = false
			l.busyTotal += l.landDur
			if err != nil {
				l.collisions++
				l.conflictedHead[pr.URL] = pr.Head
			} else {
				id := strings.TrimPrefix(pr.Branch, trunk.CandidateBranch(""))
				l.landedAt[id] = l.clock.Now()
				delete(l.enqueuedAt, pr.URL)
				l.publishedOrder = slices.DeleteFunc(l.publishedOrder, func(u string) bool { return u == pr.URL })
			}
			l.mu.Unlock()
			l.busyIO.Add(-1)
		}
	}()
}

// claimNextPR selects the oldest open non-conflicted PR, marks l.landing=true,
// and acquires 1 unit of l.busyIO before returning.
func (l *scaleLander) claimNextPR() (landtest.Pull, bool) {
	pulls, err := l.server.Pulls()
	if err != nil {
		return landtest.Pull{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	byURL := make(map[string]landtest.Pull, len(pulls))
	for _, p := range pulls {
		if p.State != landtest.Open {
			continue
		}
		if badHead, bad := l.conflictedHead[p.URL]; bad && badHead == p.Head {
			continue
		}
		delete(l.conflictedHead, p.URL)
		byURL[p.URL] = p
	}
	// Prefer exact publish FIFO order.
	for _, u := range l.publishedOrder {
		if p, ok := byURL[u]; ok {
			l.landing = true
			l.busyIO.Add(1)
			return p, true
		}
	}
	for _, p := range pulls {
		if _, ok := byURL[p.URL]; ok {
			l.landing = true
			l.busyIO.Add(1)
			return p, true
		}
	}
	return landtest.Pull{}, false
}

func (l *scaleLander) LandedCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.landedAt)
}

// NeedsServerSync reports whether Serve has not yet fetched trunk to observe a
// landed PR or a conflicted candidate.
func (l *scaleLander) NeedsServerSync(recs []lifecycle.Record) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range recs {
		if r.State != lifecycle.MergeReady {
			continue
		}
		if _, done := l.landedAt[r.Task]; done {
			return true
		}
		if r.Candidate != nil {
			if _, conflicted := l.conflictedHead[r.Candidate.Ref]; conflicted {
				return true
			}
		}
	}
	return false
}

func (l *scaleLander) HasOpenUnclaimed() bool {
	l.mu.Lock()
	if l.landing {
		l.mu.Unlock()
		return false
	}
	hasPublished := len(l.publishedOrder) > 0
	l.mu.Unlock()
	if !hasPublished {
		return false
	}
	pulls, err := l.server.Pulls()
	if err != nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range pulls {
		if p.State != landtest.Open {
			continue
		}
		if badHead, bad := l.conflictedHead[p.URL]; bad && badHead == p.Head {
			continue
		}
		return true
	}
	return false
}

func (l *scaleLander) Wait() { l.wg.Wait() }

func scaleLimits() Limits {
	l := DefaultLimits()
	l.Pass = 5 * time.Millisecond
	l.Gap = 50 * time.Millisecond
	l.ClosedGap = 150 * time.Millisecond
	l.Server = scalePollInterval
	l.Poll = scalePollInterval
	l.Idle = 30 * time.Second
	l.Retry = 10 * time.Second
	l.StartWait = 2 * time.Minute
	l.ProofWait = 2 * time.Minute
	l.Look = 2 * time.Minute
	l.Stop = 2 * time.Minute
	l.Setup = 5 * time.Minute
	l.ServerRun = 5 * time.Minute
	return l
}

func writeScaleTaskFolder(tb testing.TB, parent string, t scaleTask) string {
	tb.Helper()
	dir := filepath.Join(parent, t.ID)
	var needs []string
	for _, n := range t.Needs {
		needs = append(needs, strconv.Quote(n))
	}
	touches := []string{strconv.Quote(filepath.Join("pkg", t.ID+".txt"))}
	if t.Hotspot != "" {
		touches = append(touches, strconv.Quote(t.Hotspot))
	}
	tomlText := fmt.Sprintf("title = \"Task %s\"\nneeds = [%s]\ntouches = [%s]\n\n[[accept]]\nrule = \"it works\"\ncheck = \"test -f pkg/%s.txt\"\ndeliverable = true\n",
		t.ID, strings.Join(needs, ", "), strings.Join(touches, ", "), t.ID)
	if err := scaleWriteFile(filepath.Join(dir, "task.toml"), tomlText); err != nil {
		tb.Fatal(err)
	}
	if err := scaleWriteFile(filepath.Join(dir, "spec.md"), "# Spec "+t.ID+"\n\n## Decisions\n\n- Default.\n"); err != nil {
		tb.Fatal(err)
	}
	return dir
}

// runSpindleScale executes g under the real dispatch.Serve loop with a virtual
// clock, real git worktrees/commits, real landtest.Server, and serial landing.
func runSpindleScale(tb testing.TB, g scaleGraph) scaleMetrics {
	tb.Helper()
	realStart := time.Now()
	dir := tb.TempDir()
	remote := filepath.Join(dir, "remote.git")
	seed := filepath.Join(dir, "seed")
	repoDir := filepath.Join(dir, "repo")
	pullsDir := filepath.Join(dir, "pulls")

	scaleRunGit(tb, dir, "init", "-q", "--bare", "-b", "main", remote)
	scaleRunGit(tb, remote, "config", "gc.auto", "0")
	scaleRunGit(tb, dir, "init", "-q", "-b", "main", seed)

	ctrlText := fmt.Sprintf("max_tasks = %d\n\n[profiles.big]\nharness = %q\nlease = %q\n",
		g.Slots, scaleHarnessName, scaleLeaseDur.String())
	if err := scaleWriteFile(filepath.Join(seed, controlFile), ctrlText); err != nil {
		tb.Fatal(err)
	}
	for _, hp := range g.Hotspots {
		if err := scaleWriteFile(filepath.Join(seed, hp), scaleHotspotContent(hp, "init", false)); err != nil {
			tb.Fatal(err)
		}
	}
	scaleRunGit(tb, seed, "add", "-A")
	scaleRunGit(tb, seed, "commit", "-q", "-m", "init")
	scaleRunGit(tb, seed, "push", "-q", remote, "main")
	scaleRunGit(tb, dir, "clone", "-q", remote, repoDir)
	scaleRunGit(tb, repoDir, "config", "gc.auto", "0")
	if err := os.MkdirAll(pullsDir, 0o755); err != nil {
		tb.Fatal(err)
	}

	clock := newScaleClock()
	slotTrack := newSlotTracker(g.Slots)
	buildTrack := newSlotTracker(g.Slots)
	server := landtest.Server{Dir: pullsDir, Repo: remote}
	lander := newScaleLander(server, clock, g.LandDur)
	harness := newScaleHarness(g, clock, slotTrack, buildTrack)
	limits := scaleLimits()

	var logMu sync.Mutex
	var serveLogs []string
	var serveIO atomic.Int64
	optsFn := func() Options {
		return Options{
			Harnesses: map[string]session.Harness{scaleHarnessName: harness},
			Executors: map[string]func(Profile) executor.Executor{
				"big": func(p Profile) executor.Executor { return big.Executor{Model: p.Model, Permission: p.Permission} },
			},
			Publisher: func(_ context.Context, t *trunk.Trunk) (land.Publisher, error) {
				return scalePublisher{inner: land.PullRequests{Trunk: t, Server: server}, lander: lander}, nil
			},
			Limits:        limits,
			Now:           clock.Now,
			disableReview: true,
			Log: func(line string) {
				logMu.Lock()
				serveLogs = append(serveLogs, line)
				logMu.Unlock()
			},
			probe: func(point string) {
				if strings.HasPrefix(point, "before ") {
					serveIO.Add(1)
				} else if strings.HasPrefix(point, "after ") {
					serveIO.Add(-1)
				}
			},
		}
	}
	harness.optsFn = optsFn

	repo, err := Open(context.Background(), repoDir, optsFn())
	if err != nil {
		tb.Fatal(err)
	}

	// Add all tasks to trunk via Repo.Add in one validated commit.
	draftsDir := filepath.Join(dir, "drafts")
	var taskDirs []string
	for _, t := range g.Tasks {
		taskDirs = append(taskDirs, writeScaleTaskFolder(tb, draftsDir, t))
	}
	if _, err := repo.Add(context.Background(), AddRequest{Dirs: taskDirs}); err != nil {
		tb.Fatalf("spindle add %d tasks: %v", len(g.Tasks), err)
	}

	// Lifecycle management with guaranteed teardown on tb.Fatalf.
	var serveCancel context.CancelFunc
	var serveDone chan error
	serveRunning := false
	landCtx, landCancel := context.WithCancel(context.Background())

	stopServe := func() error {
		if !serveRunning {
			return nil
		}
		serveRunning = false
		serveCancel()
		return <-serveDone
	}
	teardown := sync.OnceFunc(func() {
		landCancel()
		lander.Wait()
		_ = stopServe()
		harness.StopAll()
	})
	tb.Cleanup(teardown)

	startServe := func() {
		serveCtx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		ready := make(chan struct{}, 1)
		r, err := Open(context.Background(), repoDir, func() Options {
			o := optsFn()
			o.Ready = func() {
				select {
				case ready <- struct{}{}:
				default:
				}
			}
			return o
		}())
		if err != nil {
			cancel()
			tb.Fatal(err)
		}
		go func() { done <- r.Serve(serveCtx) }()
		select {
		case <-ready:
			serveCancel = cancel
			serveDone = done
			serveRunning = true
		case err := <-done:
			cancel()
			tb.Fatalf("spindle serve exited before ready: %v", err)
		}
	}
	startServe()
	lander.Start(landCtx)

	killedOnce := false
	killTarget := max(1, (len(g.Tasks)*35)/100)
	realDeadline := time.Now().Add(10 * time.Minute)
	store := repo.Store()

	settleStart := time.Now()
	lastSig := ""

	for lander.LandedCount() < len(g.Tasks) {
		if err := harness.FatalErr(); err != nil {
			tb.Fatalf("spindle harness fatal: %v", err)
		}
		if time.Now().After(realDeadline) {
			logMu.Lock()
			sampleLogs := strings.Join(serveLogs[:min(20, len(serveLogs))], "\n")
			logMu.Unlock()
			tb.Fatalf("spindle scale run timed out: landed %d/%d, virtual=%s, logs:\n%s",
				lander.LandedCount(), len(g.Tasks), clock.Elapsed(), sampleLogs)
		}

		// Mid-run orchestrator kill & restart in faulted runs.
		if g.WithFaults && !killedOnce && lander.LandedCount() >= killTarget && harness.ActiveCount() > 0 {
			killedOnce = true
			if err := stopServe(); err != nil {
				tb.Fatalf("spindle serve before kill: %v", err)
			}
			startServe()
			settleStart = time.Now()
			lastSig = ""
			continue
		}

		if serveIO.Load() > 0 || harness.busyIO.Load() > 0 || lander.busyIO.Load() > 0 || lander.HasOpenUnclaimed() {
			settleStart = time.Now()
			time.Sleep(2 * time.Millisecond)
			continue
		}

		recs, _ := store.Records()
		now := clock.Now()
		var sigB strings.Builder
		fmt.Fprintf(&sigB, "L=%d,A=%d|", lander.LandedCount(), harness.ActiveCount())
		serveBusy := false
		for _, r := range recs {
			if r.State == lifecycle.Blocked {
				tb.Fatalf("spindle task %s unexpectedly blocked: %s", r.Task, r.Reason)
			}
			fmt.Fprintf(&sigB, "%s:%s:%d:%v:%v;", r.Task, r.State, r.Attempt, r.Launched, r.Proven)
			switch {
			case r.State == lifecycle.Starting && (!r.Launched || !r.Proven) && r.Refusal.Reason == "":
				if !r.Launched && len(r.Due(now)) > 0 {
					serveBusy = true
				} else if r.Launched && !r.Proven {
					serveBusy = true
				}
			case r.State == lifecycle.MergeReady && (r.Candidate == nil || r.Candidate.Ref == "") && len(r.Due(now)) > 0:
				serveBusy = true
			case r.State == lifecycle.Done && len(r.Due(now)) > 0:
				serveBusy = true
			case r.State == lifecycle.Building && r.Worktree != "":
				if _, err := os.Stat(inWorkspace(r.Worktree, claimFile)); err == nil {
					serveBusy = true
				}
			}
		}
		sig := sigB.String()
		if sig != lastSig {
			lastSig = sig
			settleStart = time.Now()
		}
		if (serveBusy || (len(recs) == 0 && lander.LandedCount() == 0)) && time.Since(settleStart) < 500*time.Millisecond {
			time.Sleep(3 * time.Millisecond)
			continue
		}

		// Quiescent: compute earliest next virtual event.
		var target time.Time
		hasTarget := false
		consider := func(t time.Time) {
			if !t.After(now) {
				t = now.Add(time.Second)
			}
			if !hasTarget || t.Before(target) {
				target, hasTarget = t, true
			}
		}
		if nextW, ok := clock.NextDeadline(); ok {
			consider(nextW)
		}
		if lander.NeedsServerSync(recs) {
			consider(now.Add(limits.Server))
		}
		if harness.NeedsSessionPoll(recs) {
			consider(now.Add(limits.Poll))
		}
		for _, r := range recs {
			if r.State == lifecycle.Building && !r.Lease.Ends.IsZero() {
				consider(r.Lease.Ends.Add(time.Second))
			}
			if r.State == lifecycle.Starting && !r.ProofBy.IsZero() {
				consider(r.ProofBy.Add(time.Second))
			}
			for _, e := range r.Effects {
				if !e.NotBefore.IsZero() && e.NotBefore.After(now) {
					consider(e.NotBefore.Add(time.Second))
				}
			}
		}
		if !hasTarget {
			consider(now.Add(limits.Server))
		}
		clock.AdvanceTo(target)
		// Let Serve react on its next real tick before checking quiescence again.
		time.Sleep(limits.Pass + 2*time.Millisecond)
		settleStart = time.Now()
	}

	endT := clock.Now()
	wallTime := endT.Sub(clock.start)
	landCancel()
	lander.Wait()
	if err := stopServe(); err != nil {
		tb.Fatalf("spindle serve shutdown: %v", err)
	}
	harness.StopAll()

	// Check for any unlanded kept work left behind in store records.
	keptWork := 0
	if finalRecs, err := store.Records(); err == nil {
		for _, r := range finalRecs {
			if r.Kept != "" {
				keptWork++
			}
		}
	}

	// Gather metrics dynamically (no hardcoded zeros).
	harness.mu.Lock()
	totalStarts := harness.totalStarts
	doubleStarts := harness.doubleStarts
	concurrentWriters := harness.concurrentWriters
	harnessCollisions := harness.mergeCollisions
	lostWork := harness.lostWork + keptWork
	firstStart := make(map[string]time.Time, len(harness.firstStart))
	for k, v := range harness.firstStart {
		firstStart[k] = v
	}
	harness.mu.Unlock()

	lander.mu.Lock()
	landedAt := make(map[string]time.Time, len(lander.landedAt))
	for k, v := range lander.landedAt {
		landedAt[k] = v
	}
	landCollisions := lander.collisions
	waitTotal := lander.waitTotal
	waitMax := lander.waitMax
	landBusy := lander.busyTotal
	lander.mu.Unlock()

	workerBusy := buildTrack.CappedBusy(clock.start, endT)
	return finalizeMetrics("spindle", g, clock.start, wallTime, time.Since(realStart),
		slotTrack, firstStart, landedAt,
		totalStarts, doubleStarts, concurrentWriters,
		harnessCollisions+landCollisions, lostWork, workerBusy,
		waitTotal, waitMax, landBusy, !g.WithFaults || killedOnce)
}

// runPlainScale executes the exact same DAG under a short, honest stateless
// concurrent-worker script baseline: polls origin/main every 15s virtual time,
// starts ready tasks up to Slots in git worktrees without touches-based holding,
// and lands through a serial land lock.
func runPlainScale(tb testing.TB, g scaleGraph) scaleMetrics {
	tb.Helper()
	realStart := time.Now()
	dir := tb.TempDir()
	remote := filepath.Join(dir, "remote.git")
	seed := filepath.Join(dir, "seed")
	repoDir := filepath.Join(dir, "repo")
	treesDir := filepath.Join(dir, "worktrees")

	scaleRunGit(tb, dir, "init", "-q", "--bare", "-b", "main", remote)
	scaleRunGit(tb, remote, "config", "gc.auto", "0")
	scaleRunGit(tb, dir, "init", "-q", "-b", "main", seed)
	for _, hp := range g.Hotspots {
		if err := scaleWriteFile(filepath.Join(seed, hp), scaleHotspotContent(hp, "init", false)); err != nil {
			tb.Fatal(err)
		}
	}
	scaleRunGit(tb, seed, "add", "-A")
	scaleRunGit(tb, seed, "commit", "-q", "-m", "init")
	scaleRunGit(tb, seed, "push", "-q", remote, "main")
	scaleRunGit(tb, dir, "clone", "-q", remote, repoDir)
	scaleRunGit(tb, repoDir, "config", "gc.auto", "0")
	if err := os.MkdirAll(treesDir, 0o755); err != nil {
		tb.Fatal(err)
	}

	clock := newScaleClock()
	slotTrack := newSlotTracker(g.Slots)
	buildTrack := newSlotTracker(g.Slots)
	var busyIO atomic.Int64

	type landReq struct {
		task       scaleTask
		worktree   string
		branch     string
		enqueuedAt time.Time
		result     chan error
	}

	var mu sync.Mutex
	landed := map[string]bool{}
	landedAt := map[string]time.Time{}
	firstStart := map[string]time.Time{}
	livePerTask := map[string]int{}
	attempts := map[string]int{}
	totalStarts := 0
	doubleStarts := 0
	concurrentWriters := 0
	mergeCollisions := 0
	lostWorkEvents := 0
	waitTotal := time.Duration(0)
	waitMax := time.Duration(0)
	landBusy := time.Duration(0)

	// Serial land queue (same LandDur and real git merge-tree onto remote main).
	// landQueued counts requests waiting in landCh; landerLanding is true while
	// the lander is processing/waiting on the active merge. The clock driver
	// waits whenever busyIO > 0 or (landQueued > 0 && !landerLanding), so a
	// newly queued request is always picked up and parked in WaitUntil before
	// virtual time advances, without stalling when multiple requests queue.
	landCh := make(chan landReq, len(g.Tasks)*4)
	var landQueued atomic.Int64
	var landerLanding atomic.Bool
	var landMu sync.Mutex
	landCtx, landCancel := context.WithCancel(context.Background())
	var landWG sync.WaitGroup
	var workersWG sync.WaitGroup

	teardown := sync.OnceFunc(func() {
		landCancel()
		landWG.Wait()
		workersWG.Wait()
	})
	tb.Cleanup(teardown)

	landWG.Add(1)
	go func() {
		defer landWG.Done()
		for {
			var req landReq
			select {
			case <-landCtx.Done():
				return
			case req = <-landCh:
			}
			busyIO.Add(1)
			landerLanding.Store(true)
			landQueued.Add(-1)

			now := clock.Now()
			wait := max(0, now.Sub(req.enqueuedAt))
			mu.Lock()
			waitTotal += wait
			if wait > waitMax {
				waitMax = wait
			}
			mu.Unlock()

			if !clock.WaitUntil(landCtx, now.Add(g.LandDur), &busyIO) {
				landerLanding.Store(false)
				select {
				case req.result <- landCtx.Err():
				case <-landCtx.Done():
				}
				return
			}

			// WaitUntil re-acquired busyIO before waking us.
			landMu.Lock()
			err := func() error {
				mu.Lock()
				already := landed[req.task.ID]
				mu.Unlock()
				if already {
					// Duplicate landing from double-claim or double-start.
					return errors.New("already landed")
				}
				if _, err := scaleGitErr(landCtx, req.worktree, "push", "-q", "-f", "origin", "HEAD:refs/heads/"+req.branch); err != nil {
					return err
				}
				base, err := scaleGitErr(landCtx, remote, "rev-parse", "refs/heads/main")
				if err != nil {
					return err
				}
				head, err := scaleGitErr(landCtx, remote, "rev-parse", "refs/heads/"+req.branch)
				if err != nil {
					return err
				}
				tree, err := scaleGitErr(landCtx, remote, "merge-tree", "--write-tree", "--no-messages", base, head)
				if err != nil {
					return fmt.Errorf("conflict: %w", err)
				}
				commit, err := scaleGitErr(landCtx, remote, "commit-tree", tree, "-p", base, "-p", head, "-m", "land "+req.task.ID)
				if err != nil {
					return err
				}
				if _, err := scaleGitErr(landCtx, remote, "update-ref", "refs/heads/main", commit, base); err != nil {
					return err
				}
				return nil
			}()
			landMu.Unlock()

			mu.Lock()
			landBusy += g.LandDur
			if err == nil {
				landed[req.task.ID] = true
				landedAt[req.task.ID] = clock.Now()
			}
			mu.Unlock()

			// Keep busyIO held across clearing landerLanding so the clock driver
			// sees (landQueued > 0 && !landerLanding) before busyIO drops, and
			// hand 1 busyIO token to the waking worker via req.result.
			landerLanding.Store(false)
			select {
			case req.result <- err:
			case <-landCtx.Done():
				busyIO.Add(-1)
				return
			}
		}
	}()

	var gitSetupMu sync.Mutex
	var activeWorkers atomic.Int64

	// Plain supervisor state (in-memory only, lost on orchestrator kill!).
	type supervisor struct {
		inFlight map[string]bool
		slots    int
	}
	sup := &supervisor{inFlight: map[string]bool{}}
	var supMu sync.Mutex

	startWorker := func(curSup *supervisor, t scaleTask) {
		mu.Lock()
		totalStarts++
		attempts[t.ID]++
		attempt := attempts[t.ID]
		if _, seen := firstStart[t.ID]; !seen {
			firstStart[t.ID] = clock.Now()
		}
		livePerTask[t.ID]++
		isDouble := livePerTask[t.ID] > 1
		if isDouble {
			doubleStarts++
			concurrentWriters++
			lostWorkEvents++ // duplicate writer overwrites/wastes concurrent work
		}
		mu.Unlock()

		activeWorkers.Add(1)
		now := clock.Now()
		slotTrack.Record(now, +1)
		busyIO.Add(1)
		workersWG.Add(1)

		go func() {
			startT := clock.Now()
			ioHeld := true
			releaseIO := func() {
				if ioHeld {
					ioHeld = false
					busyIO.Add(-1)
				}
			}
			buildingActive := false
			enterBuild := func() {
				if !isDouble && !buildingActive {
					buildingActive = true
					buildTrack.Record(clock.Now(), +1)
				}
			}
			leaveBuild := func() {
				if buildingActive {
					buildingActive = false
					buildTrack.Record(clock.Now(), -1)
				}
			}
			wtDir := filepath.Join(treesDir, fmt.Sprintf("%s-a%d", t.ID, attempt))
			branch := fmt.Sprintf("plain-%s-a%d", t.ID, attempt)

			defer func() {
				leaveBuild()
				releaseIO()
				slotTrack.Record(clock.Now(), -1)
				activeWorkers.Add(-1)
				mu.Lock()
				livePerTask[t.ID]--
				mu.Unlock()
				supMu.Lock()
				delete(curSup.inFlight, t.ID)
				curSup.slots--
				supMu.Unlock()
				// Clean up worktree asynchronously without blocking virtual time.
				busyIO.Add(1)
				gitSetupMu.Lock()
				_, _ = scaleGitErr(context.Background(), repoDir, "worktree", "remove", "--force", wtDir)
				_, _ = scaleGitErr(context.Background(), repoDir, "branch", "-D", branch)
				gitSetupMu.Unlock()
				busyIO.Add(-1)
				workersWG.Done()
			}()

			// Create worktree from latest remote main.
			gitSetupMu.Lock()
			_, _ = scaleGitErr(landCtx, repoDir, "fetch", "-q", "origin", "main")
			_, wtErr := scaleGitErr(landCtx, repoDir, "worktree", "add", "--quiet", "--no-track", "-b", branch, wtDir, "origin/main")
			gitSetupMu.Unlock()
			if wtErr != nil {
				return
			}

			enterBuild()

			// FaultDie on attempt 1: crash at 50% work, losing partial progress.
			if attempt == 1 && t.Fault == faultDie {
				if !clock.WaitUntil(landCtx, startT.Add(t.WorkDur/2), &busyIO) {
					ioHeld = false
					return
				}
				mu.Lock()
				lostWorkEvents++
				mu.Unlock()
				return
			}

			// FaultHang on attempt 1: wait until plain script's 15m watchdog
			// timeout (identical to Spindle's 15m lease). No work was produced
			// before the hang, so neither system charges lostWorkEvents.
			if attempt == 1 && t.Fault == faultHang {
				if !clock.WaitUntil(landCtx, startT.Add(scalePlainTimeout), &busyIO) {
					ioHeld = false
					return
				}
				return
			}

			// Normal build wait.
			if !clock.WaitUntil(landCtx, startT.Add(t.WorkDur), &busyIO) {
				ioHeld = false
				return
			}

			if err := scaleTaskWork(landCtx, wtDir, t); err != nil {
				return
			}

			// Submit to serial land queue; on merge conflict, resolve and retry.
			submitLand := func() (error, bool) {
				resCh := make(chan error, 1)
				enqT := clock.Now()
				req := landReq{task: t, worktree: wtDir, branch: branch, enqueuedAt: enqT, result: resCh}
				landQueued.Add(1)
				select {
				case landCh <- req:
					releaseIO()
				case <-landCtx.Done():
					landQueued.Add(-1)
					return landCtx.Err(), false
				}
				select {
				case err := <-resCh:
					// Lander transferred its busyIO token to us on result send.
					ioHeld = true
					return err, true
				case <-landCtx.Done():
					return landCtx.Err(), false
				}
			}

			for landCtx.Err() == nil {
				leaveBuild()
				err, ok := submitLand()
				if !ok {
					return
				}
				if err == nil {
					// FaultDoubleClaim: worker invokes land a second time!
					if attempt == 1 && t.Fault == faultDoubleClaim {
						_, _ = submitLand()
					}
					return
				}
				if strings.Contains(err.Error(), "already landed") {
					return
				}
				if strings.Contains(err.Error(), "conflict") {
					mu.Lock()
					mergeCollisions++
					mu.Unlock()
					enterBuild()
					if !clock.WaitUntil(landCtx, clock.Now().Add(g.ConflictDur), &busyIO) {
						ioHeld = false
						return
					}
					if err := scaleResolveMerge(landCtx, &gitSetupMu, wtDir, t); err != nil {
						return
					}
					continue
				}
				return
			}
		}()
	}

	dispatchReady := func() {
		mu.Lock()
		doneCopy := make(map[string]bool, len(landed))
		for k, v := range landed {
			doneCopy[k] = v
		}
		mu.Unlock()

		supMu.Lock()
		cur := sup
		var toLaunch []scaleTask
		for _, t := range g.Tasks {
			if cur.slots >= g.Slots {
				break
			}
			if doneCopy[t.ID] || cur.inFlight[t.ID] {
				continue
			}
			ready := true
			for _, dep := range t.Needs {
				if !doneCopy[dep] {
					ready = false
					break
				}
			}
			if !ready {
				continue
			}
			cur.inFlight[t.ID] = true
			cur.slots++
			toLaunch = append(toLaunch, t)
		}
		supMu.Unlock()

		for _, t := range toLaunch {
			startWorker(cur, t)
		}
	}

	killedOnce := false
	killTarget := max(1, (len(g.Tasks)*35)/100)
	realDeadline := time.Now().Add(10 * time.Minute)
	nextPoll := clock.Now()

	for {
		mu.Lock()
		nLanded := len(landed)
		mu.Unlock()
		if nLanded >= len(g.Tasks) {
			break
		}
		if time.Now().After(realDeadline) {
			tb.Fatalf("plain scale run timed out: landed %d/%d, virtual=%s", nLanded, len(g.Tasks), clock.Elapsed())
		}

		// Mid-run orchestrator kill & restart in faulted runs: in-memory state
		// is lost while existing workers keep running in the background.
		if g.WithFaults && !killedOnce && nLanded >= killTarget && activeWorkers.Load() > 0 {
			killedOnce = true
			supMu.Lock()
			sup = &supervisor{inFlight: map[string]bool{}}
			supMu.Unlock()
			dispatchReady()
			nextPoll = clock.Now().Add(scalePollInterval)
			continue
		}

		if !clock.Now().Before(nextPoll) {
			dispatchReady()
			nextPoll = clock.Now().Add(scalePollInterval)
		}

		if busyIO.Load() > 0 || (landQueued.Load() > 0 && !landerLanding.Load()) {
			time.Sleep(2 * time.Millisecond)
			continue
		}

		now := clock.Now()
		target := nextPoll
		if nextW, ok := clock.NextDeadline(); ok && nextW.After(now) && nextW.Before(target) {
			target = nextW
		}
		if !target.After(now) {
			target = now.Add(time.Second)
		}
		clock.AdvanceTo(target)
		time.Sleep(time.Millisecond)
	}

	endT := clock.Now()
	wallTime := endT.Sub(clock.start)
	teardown()

	workerBusy := buildTrack.CappedBusy(clock.start, endT)
	mu.Lock()
	defer mu.Unlock()
	return finalizeMetrics("plain", g, clock.start, wallTime, time.Since(realStart),
		slotTrack, firstStart, landedAt,
		totalStarts, doubleStarts, concurrentWriters,
		mergeCollisions, lostWorkEvents, workerBusy,
		waitTotal, waitMax, landBusy, !g.WithFaults || killedOnce)
}

func finalizeMetrics(
	system string,
	g scaleGraph,
	t0 time.Time,
	wallTime, realElapsed time.Duration,
	tracker *slotTracker,
	firstStart, landedAt map[string]time.Time,
	totalStarts, doubleStarts, concurrentWriters, mergeCollisions, lostWork int,
	workerBusy, waitTotal, waitMax, landBusy time.Duration,
	recovered bool,
) scaleMetrics {
	ideal := computeIdealMakespan(g)
	landedCount := len(landedAt)
	missingStarts := 0
	var readyWait time.Duration
	for _, t := range g.Tasks {
		started, ok := firstStart[t.ID]
		if !ok {
			missingStarts++
			continue
		}
		unblocked := t0
		for _, dep := range t.Needs {
			if lt, ok := landedAt[dep]; ok && lt.After(unblocked) {
				unblocked = lt
			}
		}
		readyWait += tracker.ReadyWait(unblocked, started)
	}

	slotCap := time.Duration(g.Slots) * wallTime
	idlePct := 0.0
	if slotCap > 0 {
		idlePct = float64(slotCap-workerBusy) / float64(slotCap) * 100
		if idlePct < 0 {
			idlePct = 0
		}
	}
	landUtil := 0.0
	landThroughput := 0.0
	if wallTime > 0 {
		landUtil = float64(landBusy) / float64(wallTime) * 100
		landThroughput = float64(landedCount) / wallTime.Hours()
	}
	waitAvg := time.Duration(0)
	if landedCount > 0 {
		waitAvg = waitTotal / time.Duration(landedCount)
	}
	ratio := 0.0
	if ideal > 0 {
		ratio = float64(wallTime) / float64(ideal)
	}
	return scaleMetrics{
		System:              system,
		Tasks:               len(g.Tasks),
		Slots:               g.Slots,
		Faults:              g.WithFaults,
		Seed:                g.Seed,
		IdealMakespan:       ideal,
		WallTime:            wallTime,
		MakespanRatio:       ratio,
		RealElapsed:         realElapsed,
		LandedTasks:         landedCount,
		MissingStarts:       missingStarts,
		TotalStarts:         totalStarts,
		DoubleStarts:        doubleStarts,
		ConcurrentWriters:   concurrentWriters,
		MergeCollisions:     mergeCollisions,
		LostWorkEvents:      lostWork,
		StrandedTasks:       len(g.Tasks) - landedCount,
		WorkerBusyTime:      workerBusy,
		WorkerIdlePct:       idlePct,
		ReadyWaitTotal:      readyWait,
		LandQueueWaitTotal:  waitTotal,
		LandQueueWaitAvg:    waitAvg,
		LandQueueWaitMax:    waitMax,
		LandBusyTime:        landBusy,
		LandUtilizationPct:  landUtil,
		LandThroughputPerHr: landThroughput,
		RecoveryAfterKill:   recovered,
	}
}

func formatScaleLine(m scaleMetrics) string {
	return fmt.Sprintf("%-7s seed=%d tasks=%3d slots=%2d faults=%-5v | wall=%7s ideal=%7s (%.2fx) | idle=%5.1f%% readyWait=%7s | starts=%3d dbl=%2d writers=%2d collisions=%3d lost=%2d stranded=%d | landAvg=%6s landMax=%6s landUtil=%5.1f%% tput=%5.1f/h | real=%s",
		m.System, m.Seed, m.Tasks, m.Slots, m.Faults,
		m.WallTime.Round(time.Second), m.IdealMakespan.Round(time.Second), m.MakespanRatio,
		m.WorkerIdlePct, m.ReadyWaitTotal.Round(time.Second),
		m.TotalStarts, m.DoubleStarts, m.ConcurrentWriters, m.MergeCollisions, m.LostWorkEvents, m.StrandedTasks,
		m.LandQueueWaitAvg.Round(time.Second), m.LandQueueWaitMax.Round(time.Second),
		m.LandUtilizationPct, m.LandThroughputPerHr, m.RealElapsed.Round(time.Millisecond))
}

func formatScaleSummary(n int, m scaleMetrics) string {
	return fmt.Sprintf("SUMMARY(%d graphs) %-7s tasks=%3d slots=%2d faults=%-5v | meanWall=%7s meanIdeal=%7s (%.2fx) | meanIdle=%5.1f%% meanReadyWait=%7s | sumStarts=%4d sumDbl=%2d sumWriters=%2d sumCollisions=%3d sumLost=%3d sumStranded=%d | meanLandAvg=%6s maxLandWait=%6s meanLandUtil=%5.1f%% meanTput=%5.1f/h | meanReal=%s",
		n, m.System, m.Tasks, m.Slots, m.Faults,
		m.WallTime.Round(time.Second), m.IdealMakespan.Round(time.Second), m.MakespanRatio,
		m.WorkerIdlePct, m.ReadyWaitTotal.Round(time.Second),
		m.TotalStarts, m.DoubleStarts, m.ConcurrentWriters, m.MergeCollisions, m.LostWorkEvents, m.StrandedTasks,
		m.LandQueueWaitAvg.Round(time.Second), m.LandQueueWaitMax.Round(time.Second),
		m.LandUtilizationPct, m.LandThroughputPerHr, m.RealElapsed.Round(time.Millisecond))
}

func aggregateMetrics(list []scaleMetrics) scaleMetrics {
	if len(list) == 0 {
		return scaleMetrics{}
	}
	n := len(list)
	agg := list[0]
	agg.Seed = 0
	var idealSum, wallSum, realSum, busySum, readySum, waitTotalSum, waitAvgSum, landBusySum time.Duration
	var ratioSum, idleSum, landUtilSum, tputSum float64
	agg.LandedTasks, agg.MissingStarts, agg.TotalStarts = 0, 0, 0
	agg.DoubleStarts, agg.ConcurrentWriters, agg.MergeCollisions = 0, 0, 0
	agg.LostWorkEvents, agg.StrandedTasks = 0, 0
	agg.LandQueueWaitMax = 0
	agg.RecoveryAfterKill = true
	for _, m := range list {
		idealSum += m.IdealMakespan
		wallSum += m.WallTime
		realSum += m.RealElapsed
		busySum += m.WorkerBusyTime
		readySum += m.ReadyWaitTotal
		waitTotalSum += m.LandQueueWaitTotal
		waitAvgSum += m.LandQueueWaitAvg
		landBusySum += m.LandBusyTime
		ratioSum += m.MakespanRatio
		idleSum += m.WorkerIdlePct
		landUtilSum += m.LandUtilizationPct
		tputSum += m.LandThroughputPerHr
		agg.LandedTasks += m.LandedTasks
		agg.MissingStarts += m.MissingStarts
		agg.TotalStarts += m.TotalStarts
		agg.DoubleStarts += m.DoubleStarts
		agg.ConcurrentWriters += m.ConcurrentWriters
		agg.MergeCollisions += m.MergeCollisions
		agg.LostWorkEvents += m.LostWorkEvents
		agg.StrandedTasks += m.StrandedTasks
		if m.LandQueueWaitMax > agg.LandQueueWaitMax {
			agg.LandQueueWaitMax = m.LandQueueWaitMax
		}
		agg.RecoveryAfterKill = agg.RecoveryAfterKill && m.RecoveryAfterKill
	}
	agg.IdealMakespan = idealSum / time.Duration(n)
	agg.WallTime = wallSum / time.Duration(n)
	agg.RealElapsed = realSum / time.Duration(n)
	agg.WorkerBusyTime = busySum / time.Duration(n)
	agg.ReadyWaitTotal = readySum / time.Duration(n)
	agg.LandQueueWaitTotal = waitTotalSum / time.Duration(n)
	agg.LandQueueWaitAvg = waitAvgSum / time.Duration(n)
	agg.LandBusyTime = landBusySum / time.Duration(n)
	agg.MakespanRatio = ratioSum / float64(n)
	agg.WorkerIdlePct = idleSum / float64(n)
	agg.LandUtilizationPct = landUtilSum / float64(n)
	agg.LandThroughputPerHr = tputSum / float64(n)
	return agg
}

// TestScaleSmall is a fast smoke test (12 tasks, 4 slots, with dependencies,
// hotspot collisions, and injected faults) that runs under normal `go test` and
// `-race` to ensure the scale harness never rots.
func TestScaleSmall(t *testing.T) {
	for _, tc := range []struct {
		name   string
		faults bool
	}{
		{name: "clean", faults: false},
		{name: "faults", faults: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := generateScaleGraph(1, 12, 4, tc.faults)
			spindle := runSpindleScale(t, g)
			plain := runPlainScale(t, g)

			t.Log(formatScaleLine(spindle))
			t.Log(formatScaleLine(plain))

			if spindle.LandedTasks != len(g.Tasks) || spindle.StrandedTasks != 0 {
				t.Errorf("spindle landed %d/%d tasks (stranded=%d)", spindle.LandedTasks, len(g.Tasks), spindle.StrandedTasks)
			}
			if spindle.MissingStarts != 0 {
				t.Errorf("spindle missing starts = %d, want 0", spindle.MissingStarts)
			}
			if spindle.DoubleStarts != 0 || spindle.ConcurrentWriters != 0 {
				t.Errorf("spindle double starts = %d, concurrent writers = %d, want 0", spindle.DoubleStarts, spindle.ConcurrentWriters)
			}
			if spindle.MergeCollisions != 0 {
				t.Errorf("spindle merge collisions = %d, want 0 (touches holding prevents hotspot overlap)", spindle.MergeCollisions)
			}
			if spindle.LostWorkEvents != 0 {
				t.Errorf("spindle lost work = %d, want 0", spindle.LostWorkEvents)
			}
			if !spindle.RecoveryAfterKill {
				t.Errorf("spindle did not recover after kill")
			}

			if plain.LandedTasks != len(g.Tasks) || plain.StrandedTasks != 0 {
				t.Errorf("plain landed %d/%d tasks (stranded=%d)", plain.LandedTasks, len(g.Tasks), plain.StrandedTasks)
			}
			if tc.faults && plain.LostWorkEvents == 0 {
				t.Errorf("expected plain baseline to record lost work under faults, got 0")
			}
		})
	}
}

func runScaleSuite(b *testing.B, numTasks, slots int, withFaults bool, seeds []int64) {
	b.Helper()
	var spindleRuns, plainRuns []scaleMetrics
	for i := 0; i < b.N; i++ {
		spindleRuns = spindleRuns[:0]
		plainRuns = plainRuns[:0]
		for _, seed := range seeds {
			g := generateScaleGraph(seed, numTasks, slots, withFaults)
			sm := runSpindleScale(b, g)
			pm := runPlainScale(b, g)
			b.Log(formatScaleLine(sm))
			b.Log(formatScaleLine(pm))
			if sm.LandedTasks != numTasks || sm.DoubleStarts != 0 || sm.LostWorkEvents != 0 {
				b.Fatalf("spindle invariant failed on seed %d: %+v", seed, sm)
			}
			if pm.LandedTasks != numTasks {
				b.Fatalf("plain failed to complete seed %d: %+v", seed, pm)
			}
			spindleRuns = append(spindleRuns, sm)
			plainRuns = append(plainRuns, pm)
		}
	}
	sAgg := aggregateMetrics(spindleRuns)
	pAgg := aggregateMetrics(plainRuns)
	b.Log(formatScaleSummary(len(seeds), sAgg))
	b.Log(formatScaleSummary(len(seeds), pAgg))

	b.ReportMetric(sAgg.WallTime.Seconds(), "spindle-wall-s")
	b.ReportMetric(pAgg.WallTime.Seconds(), "plain-wall-s")
	b.ReportMetric(sAgg.IdealMakespan.Seconds(), "ideal-wall-s")
	b.ReportMetric(sAgg.WorkerIdlePct, "spindle-idle-%")
	b.ReportMetric(pAgg.WorkerIdlePct, "plain-idle-%")
	b.ReportMetric(float64(sAgg.MergeCollisions), "spindle-collisions-sum")
	b.ReportMetric(float64(pAgg.MergeCollisions), "plain-collisions-sum")
	b.ReportMetric(float64(sAgg.DoubleStarts), "spindle-dbl-sum")
	b.ReportMetric(float64(pAgg.DoubleStarts), "plain-dbl-sum")
	b.ReportMetric(float64(sAgg.LostWorkEvents), "spindle-lost-sum")
	b.ReportMetric(float64(pAgg.LostWorkEvents), "plain-lost-sum")
	b.ReportMetric(sAgg.LandQueueWaitAvg.Seconds(), "spindle-land-wait-s")
	b.ReportMetric(pAgg.LandQueueWaitAvg.Seconds(), "plain-land-wait-s")
	b.ReportMetric(sAgg.LandUtilizationPct, "spindle-land-util-%")
	b.ReportMetric(pAgg.LandUtilizationPct, "plain-land-util-%")
}

// BenchmarkScale50 runs the 50-task / 10-slot scale comparison across 5 random
// DAGs (both clean and faulted). Run with:
//
//	go test -v -run=^$ -bench=BenchmarkScale50 -benchtime=1x ./internal/dispatch/...
func BenchmarkScale50(b *testing.B) {
	seeds := []int64{1, 2, 3, 4, 5}
	b.Run("clean", func(b *testing.B) { runScaleSuite(b, 50, 10, false, seeds) })
	b.Run("faults", func(b *testing.B) { runScaleSuite(b, 50, 10, true, seeds) })
}

// BenchmarkScale200 runs the 200-task / 30-slot scale comparison across 5
// random DAGs (both clean and faulted). Run with:
//
//	go test -v -run=^$ -bench=BenchmarkScale200 -benchtime=1x ./internal/dispatch/...
func BenchmarkScale200(b *testing.B) {
	seeds := []int64{1, 2, 3, 4, 5}
	b.Run("clean", func(b *testing.B) { runScaleSuite(b, 200, 30, false, seeds) })
	b.Run("faults", func(b *testing.B) { runScaleSuite(b, 200, 30, true, seeds) })
}
