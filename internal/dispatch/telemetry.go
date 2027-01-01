package dispatch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/trunk"
)

// taskMetrics accumulates lightweight per-task behavioral measurements across
// attempts and serve restarts until the task reaches a terminal state and
// emits a telemetry.Record into <storeDir>/telemetry.jsonl.
type taskMetrics struct {
	StartedAt           time.Time       `json:"started_at,omitzero"`
	Profile             string          `json:"profile,omitempty"`
	Harness             string          `json:"harness,omitempty"`
	Vendor              string          `json:"vendor,omitempty"`
	DiffAdded           int             `json:"diff_added,omitempty"`
	DiffDeleted         int             `json:"diff_deleted,omitempty"`
	DiffFiles           int             `json:"diff_files,omitempty"`
	GateRuns            int             `json:"gate_runs,omitempty"`
	GateFlakes          int             `json:"gate_flakes,omitempty"`
	LocalMisses         int             `json:"local_misses,omitempty"`
	BlockingChecks      int             `json:"blocking_checks,omitempty"`
	ReviewRounds        int             `json:"review_rounds,omitempty"`
	ReviewFailed        int             `json:"review_failed,omitempty"`
	EmittedStep         int             `json:"emitted_step,omitempty"`
	EmittedState        lifecycle.State `json:"emitted_state,omitempty"`
	LastEmittedRounds   int             `json:"last_emitted_rounds,omitempty"`
	LastEmittedReviewAt time.Time       `json:"last_emitted_review_at,omitzero"`
}

func (r *Repo) metricsDir() string {
	return filepath.Join(r.dir, "metrics")
}

func (r *Repo) loadTaskMetricsLocked(id string) taskMetrics {
	if r.dir == "" || id == "" {
		return taskMetrics{}
	}
	data, err := os.ReadFile(filepath.Join(r.metricsDir(), id+".json"))
	if err != nil {
		return taskMetrics{}
	}
	var m taskMetrics
	if json.Unmarshal(data, &m) != nil {
		return taskMetrics{}
	}
	return m
}

func (r *Repo) saveTaskMetricsLocked(id string, m taskMetrics) {
	if r.dir == "" || id == "" {
		return
	}
	dir := r.metricsDir()
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	_ = atomicfile.Write(dir, id+".json", data, 0o600)
}

func (r *Repo) removeTaskMetricsLocked(id string) {
	if r.dir == "" || id == "" {
		return
	}
	err := os.Remove(filepath.Join(r.metricsDir(), id+".json"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.Log("remove task metrics for " + id + ": " + err.Error())
	}
}

func (r *Repo) lockMetrics() func() {
	if r.metricsMu == nil {
		return func() {}
	}
	r.metricsMu.Lock()
	return r.metricsMu.Unlock
}

// noteTaskStart records initial wall-clock start time and profile/harness/vendor
// metadata when a task is dispatched.
func (r *Repo) noteTaskStart(id string, p Profile, at time.Time) {
	if id == "" {
		return
	}
	defer r.lockMetrics()()
	m := r.loadTaskMetricsLocked(id)
	if m.StartedAt.IsZero() {
		m.StartedAt = at
	}
	if p.Name != "" {
		m.Profile = p.Name
	}
	if p.Harness != "" {
		m.Harness = p.Harness
	}
	if v := p.EffectiveVendor(); v != "" {
		m.Vendor = v
	}
	r.saveTaskMetricsLocked(id, m)
}

// noteCheckMetrics records gate execution counts, local misses, blocking check
// count, and candidate diff line counts observed during checking.
func (r *Repo) noteCheckMetrics(id string, gateRuns, localMisses, blockingChecks, diffAdded, diffDeleted, diffFiles int) {
	if id == "" {
		return
	}
	defer r.lockMetrics()()
	m := r.loadTaskMetricsLocked(id)
	if m.StartedAt.IsZero() {
		m.StartedAt = r.Now()
	}
	if gateRuns > 0 {
		m.GateRuns += gateRuns
	}
	if localMisses > 0 {
		m.LocalMisses += localMisses
	}
	if blockingChecks >= 0 {
		m.BlockingChecks = blockingChecks
	}
	if diffFiles > 0 || diffAdded > 0 || diffDeleted > 0 {
		m.DiffAdded = diffAdded
		m.DiffDeleted = diffDeleted
		m.DiffFiles = diffFiles
	}
	r.saveTaskMetricsLocked(id, m)
}

// noteTaskGateFlake records a transient gate failure that passed on retry.
func (r *Repo) noteTaskGateFlake(id string) {
	if id == "" {
		return
	}
	defer r.lockMetrics()()
	m := r.loadTaskMetricsLocked(id)
	if m.StartedAt.IsZero() {
		m.StartedAt = r.Now()
	}
	m.GateFlakes++
	r.saveTaskMetricsLocked(id, m)
}

// noteReviewMetrics records a completed end-review round for id.
func (r *Repo) noteReviewMetrics(id string, passed bool) {
	if id == "" {
		return
	}
	defer r.lockMetrics()()
	m := r.loadTaskMetricsLocked(id)
	m.ReviewRounds++
	if !passed {
		m.ReviewFailed++
	}
	r.saveTaskMetricsLocked(id, m)
}

// emitTelemetryIfTerminal appends one validated telemetry.Record into
// <storeDir>/telemetry.jsonl whenever a task enters Done, Blocked (excluding
// external main_broken waits), or Cancelled. fromState and prevStep come from
// lifecycle.Result (captured under state.lock) so concurrent applies cannot
// double-emit, and per-slice counters reset after a non-final Blocked slice.
func (r *Repo) emitTelemetryIfTerminal(ctx context.Context, t *trunk.Trunk, v *view, prevGraph *task.Graph, fromState lifecycle.State, prevStep int, after lifecycle.Record) {
	if after.Task == "" || fromState == after.State || after.Step <= prevStep {
		return
	}
	// When a task leaves Blocked into an active non-terminal state (e.g. reply
	// or input_given), clear EmittedState (and LastEmittedRounds if reply
	// cleared Rounds) so a future Blocked or terminal transition emits cleanly.
	if fromState == lifecycle.Blocked && after.State != lifecycle.Blocked && !after.State.Final() {
		r.clearBlockedEmittedState(after.Task, len(after.Rounds))
		return
	}
	var outcome telemetry.Outcome
	switch after.State {
	case lifecycle.Done:
		outcome = telemetry.OutcomeDone
	case lifecycle.Blocked:
		// External trunk failures are not task/agent blocks and must not
		// inflate BlockedCount or double-count slices when trunk recovers.
		if after.BlockedBy == lifecycle.EventMainBroken {
			return
		}
		outcome = telemetry.OutcomeBlocked
	case lifecycle.Cancelled:
		outcome = telemetry.OutcomeCancelled
	case lifecycle.Planned, lifecycle.Starting, lifecycle.Building, lifecycle.Checking, lifecycle.Reviewing, lifecycle.MergeReady, lifecycle.Merging:
		return
	}

	unlock := r.lockMetrics()
	defer unlock()

	m := r.loadTaskMetricsLocked(after.Task)
	if m.EmittedState == after.State {
		return
	}

	now := r.Now().UTC()
	profileName, harnessName, vendorName := resolveTelemetryIdentity(v, prevGraph, after, m)

	diffAdded, diffDeleted, diffFiles := m.DiffAdded, m.DiffDeleted, m.DiffFiles
	if t != nil && after.Candidate != nil && after.Candidate.Base != "" && after.Candidate.Commit != "" {
		if _, stats, err := r.cachedReviewKey(ctx, t, v, after.Candidate.Base, after.Candidate.Commit, after.Task); err == nil && len(stats) > 0 {
			diffAdded, diffDeleted, diffFiles = sumDiffStats(stats)
		}
	}

	startedAt := m.StartedAt
	if startedAt.IsZero() {
		startedAt = after.LaunchedAt
	}
	if startedAt.IsZero() {
		startedAt = after.MergeReadyAt
	}
	wallSec := 0.0
	if !startedAt.IsZero() {
		if d := now.Sub(startedAt).Seconds(); d > 0 {
			wallSec = d
		}
	}

	// Only count rounds and reviews produced since the previous emitted slice
	// so Blocked -> Done/Cancelled never double-counts GateRuns, LocalMisses,
	// Swings, or ReviewSamples.
	roundOffset := min(max(m.LastEmittedRounds, 0), len(after.Rounds))
	sliceRounds := after.Rounds[roundOffset:]

	rec := telemetry.Record{
		Schema:         telemetry.SchemaVersion,
		TaskID:         after.Task,
		Attempt:        max(after.Attempt, 1),
		RecordedAt:     now,
		Profile:        profileName,
		Harness:        harnessName,
		Vendor:         vendorName,
		DiffAdded:      max(diffAdded, 0),
		DiffDeleted:    max(diffDeleted, 0),
		WallSeconds:    wallSec,
		GateRuns:       max(m.GateRuns, countGateRoundEntries(sliceRounds)),
		GateFlakes:     max(m.GateFlakes, 0),
		LocalMisses:    max(m.LocalMisses, 0),
		BlockingChecks: max(m.BlockingChecks, 0),
		Swings:         countSwings(sliceRounds),
		Outcome:        outcome,
	}

	hasFreshReview := after.Review != nil && (m.LastEmittedReviewAt.IsZero() || !after.Review.At.Equal(m.LastEmittedReviewAt))
	roundReviewTotal, roundReviewFailed := countReviewRoundStats(sliceRounds)
	reviewRounds := max(m.ReviewRounds, roundReviewTotal)
	reviewFailed := max(m.ReviewFailed, roundReviewFailed)
	if hasFreshReview || reviewRounds > 0 {
		if hasFreshReview && reviewRounds == 0 {
			reviewRounds = 1
		}
		firstPass := hasFreshReview && after.Review.Passed && reviewFailed == 0
		rec.ReviewFirstPass = &firstPass
		rec.ReviewRounds = reviewRounds
		if hasFreshReview {
			rec.ReviewCrossVendor = !after.Review.SameVendor
			rec.ReviewShards = max(after.Review.Shards, 0)
			if cov, ok := reviewCoverageFraction(after.Review.Report, diffFiles); ok {
				rec.ReviewCoverage = &cov
			}
		}
	}

	if err := telemetry.Open(r.dir).AppendRecord(rec); err != nil {
		r.Log("telemetry for " + after.Task + ": " + err.Error())
		return
	}

	// Only remove or advance metrics/<id>.json AFTER AppendRecord succeeds so
	// a crash between store.Apply and AppendRecord is recovered on restart.
	if after.State.Final() {
		r.removeTaskMetricsLocked(after.Task)
		return
	}
	m.EmittedStep = after.Step
	m.EmittedState = after.State
	m.GateRuns = 0
	m.GateFlakes = 0
	m.LocalMisses = 0
	m.ReviewRounds = 0
	m.ReviewFailed = 0
	m.StartedAt = now
	m.LastEmittedRounds = len(after.Rounds)
	if after.Review != nil {
		m.LastEmittedReviewAt = after.Review.At
	}
	r.saveTaskMetricsLocked(after.Task, m)
}

// clearBlockedEmittedState clears EmittedState (and resets LastEmittedRounds
// if Rounds were cleared, e.g. on reply) when a task leaves Blocked into an
// active non-terminal state.
func (r *Repo) clearBlockedEmittedState(id string, currentRounds int) {
	if id == "" || !exists(filepath.Join(r.metricsDir(), id+".json")) {
		return
	}
	defer r.lockMetrics()()
	m := r.loadTaskMetricsLocked(id)
	changed := false
	if m.EmittedState == lifecycle.Blocked {
		m.EmittedState = ""
		changed = true
	}
	if currentRounds < m.LastEmittedRounds {
		m.LastEmittedRounds = 0
		changed = true
	}
	if changed {
		r.saveTaskMetricsLocked(id, m)
	}
}

// recoverPendingTelemetry emits any telemetry record that was missed if serve
// crashed between store.Apply writing a terminal state and AppendRecord
// completing, and clears stale EmittedState when an out-of-process CLI reply
// moved a task out of Blocked. On idle passes with no leftover metrics files
// it does zero I/O beyond a single stat.
func (s *server) recoverPendingTelemetry(records []lifecycle.Record) {
	if s.view == nil {
		return
	}
	dir := s.metricsDir()
	if !exists(dir) {
		return
	}
	byID := make(map[string]lifecycle.Record, len(records))
	for _, rec := range records {
		byID[rec.Task] = rec
		if rec.Running() && rec.State != lifecycle.Blocked {
			// Covers out-of-process CLI `spindle task reply` moving a task
			// out of Blocked while serve was idle or restarting.
			s.clearBlockedEmittedState(rec.Task, len(rec.Rounds))
			continue
		}
		if rec.State == lifecycle.Done || rec.State == lifecycle.Cancelled || (rec.State == lifecycle.Blocked && rec.BlockedBy != lifecycle.EventMainBroken) {
			if !exists(filepath.Join(dir, rec.Task+".json")) {
				continue
			}
			unlock := s.lockMetrics()
			m := s.loadTaskMetricsLocked(rec.Task)
			unlock()
			if m.EmittedState != rec.State {
				s.emitTelemetryIfTerminal(s.ctx, s.trunk, s.view, s.prevGraph, lifecycle.Planned, 0, rec)
			}
		}
	}
	// Also recover tasks whose record was removed immediately on Done/Cancelled
	// before a crash interrupted AppendRecord.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		id, ok := strings.CutSuffix(ent.Name(), ".json")
		if !ok || id == "" {
			continue
		}
		if _, hasRec := byID[id]; hasRec {
			continue
		}
		outcome, closed := s.view.closed[id]
		if !closed || s.view.open(id) {
			continue
		}
		finalState := lifecycle.Done
		if outcome == task.Cancelled {
			finalState = lifecycle.Cancelled
		}
		unlock := s.lockMetrics()
		m := s.loadTaskMetricsLocked(id)
		unlock()
		step := max(m.EmittedStep+1, 1)
		s.emitTelemetryIfTerminal(s.ctx, s.trunk, s.view, s.prevGraph, lifecycle.Planned, 0, lifecycle.Record{
			Task:    id,
			State:   finalState,
			Step:    step,
			Attempt: 1,
			Harness: m.Harness,
		})
	}
}

func resolveTelemetryIdentity(v *view, prevGraph *task.Graph, rec lifecycle.Record, m taskMetrics) (profile, harness, vendor string) {
	profile = m.Profile
	harness = cmp.Or(rec.Harness, m.Harness)
	vendor = m.Vendor

	if v != nil {
		var tk task.Task
		var found bool
		if v.graph != nil {
			tk, found = v.graph.Task(rec.Task)
		}
		if !found && prevGraph != nil {
			tk, found = prevGraph.Task(rec.Task)
		}
		if found && profile == "" {
			profile = cmp.Or(tk.Profile, v.control.Profile)
		}
		if profile == "" {
			if def, ok := v.control.Profiles[v.control.Profile]; ok && (harness == "" || def.Harness == harness) {
				profile = def.Name
			} else if harness != "" {
				for name, p := range v.control.Profiles {
					if p.Harness == harness && (profile == "" || name < profile) {
						profile = name
					}
				}
			}
		}
		if profile == "" {
			profile = v.control.Profile
		}
		if p, err := v.control.profile(profile); err == nil {
			if profile == "" {
				profile = p.Name
			}
			if harness == "" {
				harness = p.Harness
			}
			if vendor == "" {
				vendor = p.EffectiveVendor()
			}
		}
	}

	profile = sanitizeTelemetryTag(profile, defaultProfile)
	harness = sanitizeTelemetryTag(harness, "unknown")
	if vendor == "" {
		vendor = (Profile{Harness: harness}).EffectiveVendor()
	}
	vendor = sanitizeTelemetryTag(vendor, "unknown")
	return profile, harness, vendor
}

func sanitizeTelemetryTag(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func sumDiffStats(stats []trunk.DiffStat) (added, deleted, files int) {
	for _, st := range stats {
		added += max(st.Added, 0)
		deleted += max(st.Deleted, 0)
		files++
	}
	return added, deleted, files
}

func reviewCoverageFraction(rep task.Review, diffFiles int) (float64, bool) {
	if rep.Coverage == task.CoverageFull {
		return 1.0, true
	}
	if len(rep.ReviewedFiles) > 0 && diffFiles > 0 {
		cov := float64(len(rep.ReviewedFiles)) / float64(diffFiles)
		return min(max(cov, 0.0), 1.0), true
	}
	return 0, false
}

func countReviewRoundStats(rs []rounds.Round) (total, failed int) {
	for _, rd := range rs {
		hasReview := false
		hasFail := false
		for _, res := range rd {
			if res.Rule.Kind == rounds.Question || res.Rule.Kind == rounds.Finding {
				hasReview = true
				if res.Verdict == rounds.Failed {
					hasFail = true
				}
			}
		}
		if hasReview {
			total++
			if hasFail {
				failed++
			}
		}
	}
	return total, failed
}

func countGateRoundEntries(rs []rounds.Round) int {
	n := 0
	for _, rd := range rs {
		for _, res := range rd {
			if res.Rule.Kind == rounds.Gate || res.Rule.Kind == rounds.Check {
				n++
			}
		}
	}
	return n
}

func countSwings(rs []rounds.Round) int {
	if len(rounds.Swing(rs)) > 0 {
		return 1
	}
	return 0
}

// reconcilePruneRecords runs 90-day raw-record retention pruning in the
// background on a bounded cadence (Limits.PruneRecordsEvery, default 24h).
func (s *server) reconcilePruneRecords() {
	if s.pruneBusy || s.Limits.PruneRecordsEvery <= 0 || s.Limits.RawRecordRetention <= 0 {
		return
	}
	now := s.now
	if now.IsZero() {
		now = s.Now()
	}
	if !s.lastPrune.IsZero() && now.Sub(s.lastPrune) < s.Limits.PruneRecordsEvery {
		return
	}
	recordsDir := filepath.Join(s.dir, "records")
	if !exists(recordsDir) {
		s.lastPrune = now
		return
	}
	s.pruneBusy = true
	retention := s.Limits.RawRecordRetention
	s.beside(func() func() {
		_, err := telemetry.PruneRawRecords(recordsDir, now, retention)
		return func() {
			s.pruneBusy = false
			s.lastPrune = now
			s.fault("prune raw records", err)
		}
	})
}

// reconcilePackClosed packs docs/spindle/closed/<id>.tsv files into
// docs/spindle/closed.tsv in one trunk commit once at least
// Limits.PackClosedThreshold (default 200) valid files exist.
func (s *server) reconcilePackClosed() {
	if !s.looks.asked || s.view == nil || s.packBusy || len(s.view.ClosedProblems) > 0 {
		return
	}
	threshold := s.Limits.PackClosedThreshold
	if threshold <= 0 {
		threshold = task.DefaultPackClosedThreshold
	}
	if len(s.view.UnpackedClosed) < threshold {
		return
	}
	if s.packLastCommit == s.view.Commit {
		return
	}
	now := s.now
	if now.IsZero() {
		now = s.Now()
	}
	if !s.packRetryAfter.IsZero() && now.Before(s.packRetryAfter) {
		return
	}
	// Verify enough valid files exist before launching a background commit.
	validCount := 0
	for _, f := range s.view.UnpackedClosed {
		if _, err := f.Closings(); err == nil {
			validCount++
		}
	}
	if validCount < threshold {
		return
	}
	commitAtStart := s.view.Commit
	gatesAtStart := s.view.gates
	s.packBusy = true
	s.beside(func() func() {
		ctx, cancel := s.within(s.ctx, s.Limits.ServerRun)
		defer cancel()
		packCommit, packed, err := s.trunk.PackClosed(ctx, threshold)
		if err == nil && packed > 0 && packCommit != "" {
			s.carryForwardGateProofs(commitAtStart, packCommit, gatesAtStart)
		}
		return func() {
			s.packBusy = false
			s.fault("pack closed.tsv", err)
			if err != nil {
				s.packRetryAfter = s.Now().Add(s.Limits.Retry)
				return
			}
			s.packRetryAfter = time.Time{}
			s.packLastCommit = commitAtStart
			if packed > 0 {
				s.looks.server.next = time.Time{}
			}
		}
	})
}
