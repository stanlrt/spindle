package dispatch

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// startSessions gives the free slots away, first to the tasks that wait in
// starting, then to new ones.
func (s *server) startSessions() {
	for _, r := range s.records() {
		if r.State == lifecycle.Starting {
			s.apply(r.Task, lifecycle.GiveSlotBack{})
			s.askHarness(r)
		}
	}
	f, err := s.store.Facts()
	if s.fault("read the store", err); err != nil {
		return
	}
	for _, id := range lifecycle.ToLaunch(s.records(), f) {
		r, err := s.store.Record(id)
		if err != nil {
			continue
		}
		if s.claimed(r) {
			continue // the claim is dealt with first
		}
		if name, ok := s.mayStart(r); ok {
			s.apply(id, lifecycle.Input{Event: lifecycle.EventLaunch, Harness: name, MaxTasks: s.view.control.MaxTasks})
		}
	}
	for s.startTask() {
	}
}

// askHarness follows a change of the profile, and asks a harness that refused
// whether it still does.
func (s *server) askHarness(r lifecycle.Record) {
	f, err := s.store.Facts()
	if err != nil || r.Launched {
		return
	}
	_, p, err := s.plan(s.view, r.Task)
	if err != nil {
		return // mayStart tells it
	}
	refusal := f.Harnesses[p.Harness].Refusal
	if p.Harness == r.Harness && (refusal.Reason == "" || waits(refusal, f)) {
		return
	}
	if why, ok := s.mayPreflight(p.Harness); ok && why == nil {
		s.apply(r.Task, lifecycle.LaunchAccepted{Harness: p.Harness})
	} else if ok && !waits(refusal, f) {
		s.apply(r.Task, lifecycle.LaunchRefused{Harness: p.Harness, Reason: why.Error()})
	}
}

// waits reports whether a refusal is too young to ask again.
func waits(r lifecycle.Refused, f lifecycle.Facts) bool {
	return r.Reason != "" && f.Now.Before(r.At.Add(f.Limits.Retry))
}

// mayStart asks everything that can refuse a session for the task, and notes a
// refusal. ok is false also while an answer is on its way.
func (s *server) mayStart(r lifecycle.Record) (harness string, ok bool) {
	t, p, err := s.plan(s.view, r.Task)
	if err == nil {
		_, err = s.prepare(t, p, s.sample(t))
	}
	if err != nil {
		s.apply(r.Task, lifecycle.LaunchRefused{Reason: err.Error()})
		return "", false
	}
	why, known := s.mayPreflight(p.Harness)
	if known && why != nil {
		s.apply(r.Task, lifecycle.LaunchRefused{Harness: p.Harness, Reason: why.Error()})
	}
	return p.Harness, known && why == nil
}

// startTask starts the first task of the graph that may start. It returns true
// when the graph must be read again.
func (s *server) startTask() bool {
	if s.view.controlErr != nil || !s.looks.asked {
		return false
	}
	entries := s.view.graph.Views(s.live(s.records()))
	for _, e := range entries {
		if e.View == task.Ready || e.View == task.Held {
			if branch, dir := s.leftovers(e.ID); branch != "" || dir != "" {
				return s.keepLeftovers(e.ID, branch, dir)
			}
		}
	}
	f, err := s.store.Facts()
	if err != nil || f.Slots.Used+f.Slots.Waiting >= s.view.control.MaxTasks {
		return false
	}
	for _, e := range entries {
		if e.View != task.Ready {
			continue
		}
		r, err := s.store.Record(e.ID)
		if err != nil {
			continue
		}
		if waits(r.Refusal, f) {
			continue
		}
		if _, p, err := s.plan(s.view, e.ID); err == nil && waits(f.Harnesses[p.Harness].Refusal, f) {
			continue
		}
		name, ok := s.mayStart(r)
		if !ok {
			continue
		}
		if f.Harnesses[name].Refusal.Reason != "" {
			s.apply(e.ID, lifecycle.LaunchAccepted{Harness: name})
		}
		if _, ok := s.apply(e.ID, lifecycle.Input{
			Event: lifecycle.EventDispatch, Ready: true, MaxTasks: s.view.control.MaxTasks, Harness: name, Blobs: s.view.blobs(e.ID),
		}); ok {
			s.apply(e.ID, lifecycle.Input{Event: lifecycle.EventLaunch, Harness: name, MaxTasks: s.view.control.MaxTasks})
			return true
		}
	}
	return false
}

// leftovers finds the work on a task that has no record.
func (s *server) leftovers(id string) (branch, dir string) {
	if s.view.builders[id] != "" {
		branch = trunk.BuilderBranch(id)
	}
	if d := s.worktreeOf(s.view.control, id); exists(d) {
		dir = d
	}
	return branch, dir
}

func (s *server) keepLeftovers(id, branch, dir string) bool {
	_, p, err := s.plan(s.view, id)
	if err != nil {
		p.Harness = "" // the launch after the reply tells it
	}
	_, ok := s.apply(id, lifecycle.Input{
		Event: lifecycle.EventBranchFound, Branch: branch, Worktree: dir, Harness: p.Harness, Blobs: s.view.blobs(id),
	})
	return ok
}

// plan returns an open task and its profile, or why no session can start.
func (r *Repo) plan(v *view, id string) (task.Task, Profile, error) {
	t, ok := v.graph.Task(id)
	if !ok {
		return t, Profile{}, fmt.Errorf("%s has no folder on trunk", id)
	}
	if problems := v.graph.Problems(id); len(problems) > 0 {
		return t, Profile{}, problems[0]
	}
	p, err := v.control.profile(t.Profile)
	return t, p, err
}

// recordsOf is the folder with the raw records of an attempt. They stay after
// the cleanup.
func (r *Repo) recordsOf(id string, attempt int) string {
	return filepath.Join(r.dir, "records", id, fmt.Sprint(attempt))
}

// live is what the graph must know about the tasks in progress.
func (s *server) live(records []lifecycle.Record) task.Live {
	l := task.Live{Shared: s.view.control.Shared}
	for _, r := range records {
		if !r.Running() {
			continue
		}
		l.Running = append(l.Running, s.running(r.Task, r.WaitsForPerson()))
	}
	// A record that cannot be read may stand for a session at work.
	for _, id := range s.unreadable() {
		l.Running = append(l.Running, s.running(id, false))
	}
	return l
}

func (s *server) running(id string, waits bool) task.Running {
	run := task.Running{ID: id, WaitsForPerson: waits}
	if tip := s.view.builders[id]; tip != "" {
		m, known := s.merges[tip]
		run.Changed, run.Unknown = m.Changed, !known || m.Unrelated || m.Missing
	}
	return run
}

// unreadable lists the tasks whose record this version cannot read.
func (r *Repo) unreadable() []string {
	_, err := r.store.Records()
	var ids []string
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if broken := (*lifecycle.UnreadableError)(nil); errors.As(e, &broken) {
				ids = append(ids, broken.Task)
			}
		}
	}
	return ids
}
