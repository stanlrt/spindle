package dispatch

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/taskstatus"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/trunk"
)

// DraftError is a folder that `task add` cannot read as a task.
type DraftError struct{ Err error }

func (e *DraftError) Error() string { return e.Err.Error() }

func (e *DraftError) Unwrap() error { return e.Err }

// ControlError is a .spindle.toml with which Serve does not start.
type ControlError struct{ Err error }

func (e *ControlError) Error() string { return e.Err.Error() }

func (e *ControlError) Unwrap() error { return e.Err }

// Serving reports whether a Serve runs. It holds the lock for a moment, so a
// Serve that starts just then must try again.
func (r *Repo) Serving() (bool, error) {
	lock := filepath.Join(r.dir, "serve.lock")
	if !exists(lock) {
		return false, nil
	}
	unlock, free, err := flock.TryLock(lock)
	if free {
		unlock()
	}
	return err == nil && !free, err
}

// Board is what `spindle status` shows.
type Board struct {
	taskstatus.Input
	open   int
	closed []task.ClosedFile
}

// Used reports whether the repository has or had tasks, or has advisory plugin
// configuration warnings to report.
func (b Board) Used() bool { return b.Busy() || len(b.closed) > 0 || len(b.PluginWarnings) > 0 }

// Busy reports whether a task is open, or something is left of a closed one.
func (b Board) Busy() bool {
	return b.open > 0 || len(b.Records) > 0 || len(b.Unreadable) > 0 || len(b.SetAside) > 0
}

// Knows reports whether the task is open or has a record.
func (b Board) Knows(id string) bool {
	if b.Graph != nil {
		if _, open := b.Graph.Task(id); open {
			return true
		}
	}
	for _, r := range b.Records {
		if r.Task == id {
			return true
		}
	}
	for _, u := range b.Unreadable {
		if u.Task == id {
			return true
		}
	}
	return false
}

// Closing returns the last closing line of a task, or its parse problem when
// docs/spindle/closed/<id>.tsv exists but cannot be read by this version.
func (b Board) Closing(id string) (task.Closing, error, bool) {
	for _, f := range b.closed {
		if f.ID != id {
			continue
		}
		lines, err := f.Closings()
		if err != nil {
			return task.Closing{}, err, true
		}
		return lines[len(lines)-1], nil, true
	}
	return task.Closing{}, nil, false
}

// Board reads the local copy of trunk and the store. It asks no server and
// writes nothing. In a repository without a usable trunk that never ran a task,
// it is empty.
func (r *Repo) Board(ctx context.Context) (Board, error) {
	b, err := r.readBoard(ctx)
	if errors.As(err, new(*trunk.SetupError)) && !r.hasStoreData() {
		return Board{}, nil
	}
	return b, err
}

// hasStoreData reports whether the store holds any task records, unreadable
// records, set-aside copies, harness state, or an active serve lock. An empty
// store folder (or one that holds only a refusal log) does not count.
func (r *Repo) hasStoreData() bool {
	if !exists(r.dir) {
		return false
	}
	if serving, err := r.Serving(); err != nil || serving {
		return true
	}
	if records, unreadable, err := r.readRecords(); err != nil || len(records) > 0 || len(unreadable) > 0 {
		return true
	}
	if copies, err := r.store.SetAside(); err != nil || len(copies) > 0 {
		return true
	}
	if h, err := r.store.Harnesses(); err != nil || len(h) > 0 {
		return true
	}
	return false
}

func (r *Repo) readBoard(ctx context.Context) (b Board, err error) {
	t, err := r.openTrunk(ctx)
	if err != nil {
		return b, err
	}
	v, err := r.readView(ctx, t, nil)
	if err != nil {
		return b, err
	}
	b.Now, b.Graph, b.open, b.closed = r.Now(), v.graph, len(v.State.Folders), v.State.Closed
	if v.controlErr != nil {
		b.Faults = append(b.Faults, v.controlErr.Error())
	}
	for _, p := range v.ClosedProblems {
		b.Faults = append(b.Faults, p.Error())
	}
	if b.Serving, err = r.Serving(); err != nil {
		return b, err
	}
	if b.Harnesses, err = r.store.Harnesses(); err != nil {
		return b, err
	}
	if b.SetAside, err = r.store.SetAside(); err != nil {
		return b, err
	}
	if b.Records, b.Unreadable, err = r.readRecords(); err != nil {
		return b, err
	}
	// The eyes of a server that never runs, as in collisions.
	s := &server{Repo: r, ctx: ctx, trunk: t, view: v, merges: map[string]trunk.Merge{}, faults: map[string]string{}}
	s.readMerges(b.Records)
	b.Live = s.live(b.Records)
	b.Refused = s.refusedTasks(b.Graph.Views(b.Live))
	b.PolicyWarnings = v.control.Policy.WithoutPaths()
	b.PluginWarnings = r.missingPluginCapabilities(v)
	b.AutoLand = r.Backend != nil
	b.Decisions = map[string]mergepolicy.Decision{}
	b.Conditions = map[string][]taskstatus.ConditionStatus{}
	b.Open = map[string]string{}
	for _, rec := range b.Records {
		if c := r.openCommand(rec); c != "" {
			b.Open[rec.Task] = c
		}
		if tk, open := v.graph.Task(rec.Task); open && len(tk.HumanConditions()) > 0 {
			var (
				changed    []string
				candNonKey string
				preMerge   *trunk.Merge
			)
			if rec.Accepted != "" {
				if m, ok := s.merges[rec.Accepted]; ok {
					preMerge = &m
					changed = m.Changed
				}
			}
			if rec.Candidate != nil {
				if rk, stats, _, nc, ok := s.candidateReviewInfo(rec); ok {
					candNonKey = reviewDiffKey(tk, stats, rk)
					changed = nc
				}
			}
			statuses, _, _ := r.evaluateConditions(ctx, t, v, rec, tk, changed, candNonKey, preMerge)
			if len(statuses) > 0 {
				b.Conditions[rec.Task] = statuses
			}
		}
		if rec.State == lifecycle.MergeReady && rec.Candidate != nil {
			if tk, open := v.graph.Task(rec.Task); open {
				if bp, perr := v.control.profile(tk.Profile); perr == nil {
					if rk, stats, allFiles, nonClosing, ok := s.candidateReviewInfo(rec); ok {
						unproven := s.unprovenBlockingGates(v, tk, nonClosing, rec.Candidate.Base)
						nonPart := nonPartDiffStats(tk, stats)
						nonPartPaths := nonClosingPaths(nonPart)
						allReviewFiles := candidateFiles(nonPartPaths, tk.ID)
						rKey := reviewDiffKey(tk, stats, rk)
						hasCurrentReview := rec.Review != nil && rec.Review.Passed && rKey != "" && rec.Review.Key == rKey
						fastPath := !hasCurrentReview &&
							fastPathEligible(v, tk, bp, nonPart, allReviewFiles, rec, len(unproven) == 0) &&
							len(r.pluginReviewQuestions(ctx, v, nonPartPaths)) == 0
						dec := evaluateMergePolicy(v, rec, bp, allFiles, rKey, fastPath || len(nonPartPaths) == 0)
						if len(unproven) > 0 {
							dec.Waits = true
							reason := "unproven blocking gate(s): " + strings.Join(unproven, ", ")
							if dec.Reason != "" {
								dec.Reason += "; " + reason
							} else {
								dec.Reason = reason
							}
						}
						b.Decisions[rec.Task] = dec
					}
				}
			}
		}
	}
	if _, err := r.attemptHere(); !errors.Is(err, ErrNoTask) {
		b.By = lifecycle.Builder
	}
	cachePath := filepath.Join(r.dir, "model-priors.json")
	if bs, terr := telemetry.SummarizeStoreWithPriors(telemetry.Open(r.dir), telemetry.Options{}, cachePath, ""); terr == nil {
		b.BlendedTelemetry = &bs
		if bs.Summary.TotalRecords > 0 {
			sum := bs.Summary
			b.Telemetry = &sum
		}
	}
	return b, nil
}

// refusedTasks says why a task that waits only for its turn could not start. No
// record keeps that. It asks no harness.
func (s *server) refusedTasks(entries []task.Entry) map[string]string {
	out := map[string]string{}
	if s.view.control.Profiles == nil {
		return out // .spindle.toml cannot be read, which holds back every task
	}
	for _, e := range entries {
		if e.View != task.Ready && e.View != task.Held {
			continue
		}
		t, p, err := s.plan(s.view, e.ID)
		if err == nil && s.view.controlErr == nil {
			_, err = s.prepare(t, p, s.sample(t))
		}
		if err != nil {
			out[e.ID] = err.Error()
		}
	}
	return out
}

// readRecords also returns the records that this version cannot read.
func (r *Repo) readRecords() ([]lifecycle.Record, []*lifecycle.UnreadableError, error) {
	records, err := r.store.Records()
	if err == nil {
		return records, nil, nil
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return nil, nil, err
	}
	var unreadable []*lifecycle.UnreadableError
	for _, e := range joined.Unwrap() {
		var u *lifecycle.UnreadableError
		if !errors.As(e, &u) {
			return nil, nil, e
		}
		unreadable = append(unreadable, u)
	}
	return records, unreadable, nil
}
