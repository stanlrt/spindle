// Package status builds, writes and reads .spindle/status.json, the public
// progress snapshot (spec §3.9). Build decides every value; the renderers in
// render.go only format them.
//
// Every write of status.json takes the status lock (status.json.lock): Write
// waits up to 2 s for it, PatchJobAlert up to 500 ms for a set and 2 s for a
// clear. The next pass is authoritative: a patch is a best-effort update
// between passes.
package status

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

// Schema is the version of the status.json contract. Adding a key keeps it;
// renaming or removing one bumps it.
const Schema = 1

const (
	kindAgent  = model.StepKindAgent
	kindHuman  = model.StepKindHuman
	kindAuto   = model.StepKindAuto
	alertNeeds = graph.AlertNeedsYou
)

// Snapshot is the content of status.json. Key order is the contract order.
type Snapshot struct {
	Schema        int       `json:"schema"`
	Run           string    `json:"run"`
	Active        bool      `json:"active"`
	Outcome       string    `json:"outcome,omitempty"`
	Updated       time.Time `json:"updated"`
	Phase         string    `json:"phase"`
	Alert         *Alert    `json:"alert"`
	Percent       int       `json:"percent"`
	Done          int       `json:"done"`
	Total         int       `json:"total"`
	Batch         string    `json:"batch,omitempty"`
	Running       []string  `json:"running"`
	Jobs          []string  `json:"jobs,omitempty"`
	Next          []string  `json:"next"`
	CostUSD       *float64  `json:"cost_usd"`
	CostEstimated bool      `json:"cost_estimated"`
	CostPartial   bool      `json:"cost_partial"`
}

// Alert is the most urgent nested state: kind is needs-you, late or queued.
type Alert struct {
	Kind   string `json:"kind"`
	Step   string `json:"step"`
	Reason string `json:"reason"`
}

// Cost is the cost so far. USD is nil when no step is priced.
type Cost struct {
	USD       *float64
	Estimated bool
	// Partial is true when an agent step has no price or no measurement, so
	// USD undercounts.
	Partial bool
}

// Build returns the snapshot after a pass. With a decision (d non-nil) the
// graph supplies phase, alert, progress and next. Without one, those carry
// over from prev, and the rest comes from the run state. prev from another
// run is ignored.
func Build(prev *Snapshot, rs *state.RunState, d *graph.Decision, live []string, c Cost, now time.Time) Snapshot {
	if prev != nil && prev.Run != rs.ID {
		prev = nil
	}
	finished := rs.Finished != nil
	s := Snapshot{
		Schema:        Schema,
		Run:           rs.ID,
		Active:        !finished,
		Outcome:       rs.Outcome,
		Updated:       now.UTC().Truncate(time.Second),
		CostUSD:       c.USD,
		CostEstimated: c.Estimated,
		CostPartial:   c.Partial,
		Batch:         batchOf(rs),
	}
	s.Running, s.Jobs = runningOf(rs, live)

	if d != nil {
		s.Phase = string(d.Phase)
		s.Alert = alertOf(d.Alert)
		s.Done, s.Total = d.Progress.Done, d.Progress.Total
		s.Next = nextOf(rs, d)
	} else {
		s.Phase = string(graph.RunPlanning)
		if prev != nil {
			s.Phase = prev.Phase
			s.Done, s.Total = prev.Done, prev.Total
			s.Alert = carriedAlert(prev.Alert, rs)
			s.Next = carriedNext(prev.Next, rs)
		}
		if h := humanAlert(rs); h != nil && (s.Alert == nil || s.Alert.Kind != alertNeeds) {
			s.Alert = h
		}
		if s.Next == nil {
			s.Next = []string{}
		}
	}

	if finished {
		s.Phase = string(graph.RunFinished)
	}
	s.Percent = percentOf(s.Done, s.Total, finished)
	return s
}

func percentOf(done, total int, finished bool) int {
	if finished {
		return 100
	}
	if total <= 0 {
		return 0
	}
	return min(max(100*done/total, 0), 99)
}

// batchOf is "<k>/<n>" for the first batch with an uncommitted leaf, or ""
// when there are no batches or every batch is committed.
func batchOf(rs *state.RunState) string {
	n := len(rs.Batches)
	for i, batch := range rs.Batches {
		for _, task := range batch {
			if it := rs.Items[task]; it == nil || !it.Committed {
				return fmt.Sprintf("%d/%d", i+1, n)
			}
		}
	}
	return ""
}

// runningOf is the sorted agent steps that run, plus the live command steps,
// without duplicates. jobs is the sorted command steps it added from live;
// the agents are the rest.
func runningOf(rs *state.RunState, live []string) (running, jobs []string) {
	out := []string{}
	for id, r := range rs.Steps {
		if r.State == state.StepRunning && r.Kind == kindAgent && !state.Archived(id) {
			out = append(out, id)
		}
	}
	for _, id := range live {
		if !slices.Contains(out, id) {
			out = append(out, id)
			jobs = append(jobs, id)
		}
	}
	slices.Sort(out)
	slices.Sort(jobs)
	return out, jobs
}

// nextOf lists the ready steps in order, skipping auto steps and steps that
// already run.
func nextOf(rs *state.RunState, d *graph.Decision) []string {
	out := []string{}
	for _, a := range d.Ready {
		if a.Step.Kind == kindAuto || running(rs, a.Step.ID) {
			continue
		}
		out = append(out, a.Step.ID)
	}
	return out
}

func running(rs *state.RunState, id string) bool {
	r := rs.Steps[id]
	return r != nil && r.State == state.StepRunning
}

// carriedNext drops the prev next ids that are now done or running.
func carriedNext(prev []string, rs *state.RunState) []string {
	out := []string{}
	for _, id := range prev {
		if r := rs.Steps[id]; r != nil && (r.State == state.StepDone || r.State == state.StepRunning) {
			continue
		}
		out = append(out, id)
	}
	return out
}

// carriedAlert keeps a carried alert unless its step record is now done.
func carriedAlert(a *Alert, rs *state.RunState) *Alert {
	if a == nil {
		return nil
	}
	if r := rs.Steps[a.Step]; r != nil && r.State == state.StepDone {
		return nil
	}
	c := *a
	return &c
}

// humanAlert is a needs-you alert for the first running human step by id,
// or nil. needs-you outranks a carried late or queued alert. A controller
// human step (human/fix-waves, human/parent-*) raises none.
func humanAlert(rs *state.RunState) *Alert {
	var ids []string
	for id, r := range rs.Steps {
		if r.State == state.StepRunning && r.Kind == kindHuman && !state.Archived(id) && !graph.IsControllerHumanStep(id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	r := rs.Steps[ids[0]]
	return &Alert{Kind: alertNeeds, Step: ids[0], Reason: r.Reason}
}

func alertOf(a *graph.Alert) *Alert {
	if a == nil {
		return nil
	}
	return &Alert{Kind: a.Kind, Step: a.Step, Reason: a.Reason}
}

// writeLockWait bounds how long Write waits for the status lock.
const writeLockWait = 2 * time.Second

// lockPath is the lock file that serializes every write of status.json.
func lockPath(root string) string { return workspace.StatusFile(root) + ".lock" }

// writeFile stores s atomically in the existing .spindle directory. The
// caller holds the status lock.
func writeFile(root string, s Snapshot) error {
	path := workspace.StatusFile(root)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("status: encode: %w", err)
	}
	return state.WriteFileAtomic(filepath.Dir(path), filepath.Base(path), append(b, '\n'))
}

// Write stores s as <root>/.spindle/status.json. It writes nothing when the
// content matches the file on disk, ignoring updated. The caller holds the
// run's engine lock. Write also takes the status lock, which orders it
// against PatchJobAlert; it fails when that lock stays busy for 2 s.
func Write(root string, s Snapshot) error {
	dir := filepath.Dir(workspace.StatusFile(root))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("status: create %s: %w", dir, err)
	}
	unlock, err := flock.Lock(lockPath(root), writeLockWait)
	if err != nil {
		return fmt.Errorf("status: write: %w", err)
	}
	defer unlock()
	if old, err := Read(root); err == nil && old != nil {
		a, errA := canonical(*old)
		b, errB := canonical(s)
		if errA == nil && errB == nil && bytes.Equal(a, b) {
			return nil
		}
	}
	return writeFile(root, s)
}

// canonical is the snapshot's JSON with updated cleared and null lists read
// as empty.
func canonical(s Snapshot) ([]byte, error) {
	s.Updated = time.Time{}
	if s.Running == nil {
		s.Running = []string{}
	}
	if s.Next == nil {
		s.Next = []string{}
	}
	return json.Marshal(s)
}

// Read loads <root>/.spindle/status.json. A missing file gives nil, nil. A
// malformed file, or a schema above Schema, is an error. A null list reads
// as empty.
func Read(root string) (*Snapshot, error) {
	b, err := os.ReadFile(workspace.StatusFile(root))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("status: read: %w", err)
	}
	var s Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("status: parse %s: %w", filepath.Base(workspace.StatusFile(root)), err)
	}
	if s.Schema > Schema {
		return nil, fmt.Errorf("status: schema %d is newer than %d", s.Schema, Schema)
	}
	if s.Running == nil {
		s.Running = []string{}
	}
	if s.Next == nil {
		s.Next = []string{}
	}
	return &s, nil
}
