package dispatch

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// startSessions gives the free slots away, first to the tasks that wait in
// starting or reviewing, then to new ones.
func (s *server) startSessions() {
	for _, r := range s.records() {
		if r.State == lifecycle.Starting || r.State == lifecycle.Reviewing {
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
		if r.State == lifecycle.Starting && s.claimed(r) {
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
// whether it still does (in both Starting and Reviewing).
func (s *server) askHarness(r lifecycle.Record) {
	f, err := s.store.Facts()
	if err != nil {
		return
	}
	if r.State == lifecycle.Starting && r.Launched {
		return
	}
	if _, active := r.Effect(lifecycle.Review); r.State == lifecycle.Reviewing && active {
		return
	}
	t, p, err := s.plan(s.view, r.Task)
	if err != nil {
		return // mayStart tells it
	}
	wantHarness := p.Harness
	wantPermission := p.Permission
	curHarness := r.Harness
	if r.State == lifecycle.Reviewing {
		curHarness = r.ReviewHarness
		if curHarness == "" {
			curHarness = r.Harness
		}
		dual := false
		if r.Candidate != nil {
			if _, stats, _, _, ok := s.candidateReviewInfo(r); ok {
				nonPartPaths := nonClosingPaths(nonPartDiffStats(t, stats))
				dual = requiresDualVendor(s.view, candidateFiles(nonPartPaths, t.ID), nil)
			}
		}
		profiles, _, selErr := s.selectReviewerProfiles(s.view.control, p, dual)
		if selErr != nil || len(profiles) == 0 {
			return
		}
		wantHarness = profiles[0].Harness
		wantPermission = reviewerPermission(profiles[0])
	}
	refusal := f.Harnesses[wantHarness].Refusal
	permScoped := s.hasPermissionPreflight(wantHarness)
	if wantHarness == curHarness && (refusal.Reason == "" || waits(refusal, f)) {
		return
	}
	activeRefusal := refusal
	if permScoped && r.Refusal.Reason != "" {
		activeRefusal = r.Refusal
	}
	if why, ok := s.mayPreflight(wantHarness, wantPermission); ok && why == nil {
		s.apply(r.Task, lifecycle.LaunchAccepted{Harness: wantHarness})
	} else if ok && !waits(activeRefusal, f) {
		s.apply(r.Task, s.preflightRefusal(wantHarness, why))
	}
}

// hasPermissionPreflight reports whether harnessName implements
// session.PermissionPreflighter, meaning a preflight failure is specific to a
// permission mode rather than the entire harness.
func (s *server) hasPermissionPreflight(harnessName string) bool {
	h, err := s.harness(harnessName)
	if err != nil {
		return false
	}
	_, ok := h.(session.PermissionPreflighter)
	return ok
}

// preflightRefusal returns a task-scoped LaunchRefused when harnessName
// implements session.PermissionPreflighter (so a failure under one permission
// mode does not poison harness-wide refusals for tasks using another mode),
// and a harness-scoped LaunchRefused otherwise.
func (s *server) preflightRefusal(harnessName string, why error) lifecycle.LaunchRefused {
	if s.hasPermissionPreflight(harnessName) {
		return lifecycle.LaunchRefused{Reason: why.Error()}
	}
	return lifecycle.LaunchRefused{Harness: harnessName, Reason: why.Error()}
}

// waits reports whether a refusal is too young to ask again.
func waits(r lifecycle.Refused, f lifecycle.Facts) bool {
	return r.Reason != "" && f.Now.Before(r.At.Add(f.Limits.Retry))
}

// mayStart asks everything that can refuse a session for the task, and notes a
// refusal. ok is false also while an answer is on its way.
func (s *server) mayStart(r lifecycle.Record) (harness string, ok bool) {
	t, p, err := s.plan(s.view, r.Task)
	if r.State == lifecycle.Reviewing {
		if err != nil {
			s.apply(r.Task, lifecycle.LaunchRefused{Reason: err.Error()})
			return "", false
		}
		dual := false
		if r.Candidate != nil {
			if _, stats, _, _, infoOK := s.candidateReviewInfo(r); infoOK {
				nonPartPaths := nonClosingPaths(nonPartDiffStats(t, stats))
				dual = requiresDualVendor(s.view, candidateFiles(nonPartPaths, t.ID), nil)
			}
		}
		profiles, _, selErr := s.selectReviewerProfiles(s.view.control, p, dual)
		if selErr != nil {
			// Configuration refusal (e.g. cross_vendor = "require" or dual_vendor
			// with only one vendor): record refusal without starting Review or
			// blaming any healthy harness.
			s.apply(r.Task, lifecycle.LaunchRefused{Reason: selErr.Error()})
			return "", false
		}
		if len(profiles) == 0 {
			return p.Harness, true
		}
		// Preflight EVERY selected reviewer harness (for dual-vendor too).
		for _, rp := range profiles {
			why, known := s.mayPreflight(rp.Harness, reviewerPermission(rp))
			if !known {
				return "", false
			}
			if why != nil {
				s.apply(r.Task, s.preflightRefusal(rp.Harness, why))
				return "", false
			}
		}
		return profiles[0].Harness, true
	}
	if err == nil {
		_, err = s.prepare(t, p, s.sample(t))
	}
	if err != nil {
		s.apply(r.Task, lifecycle.LaunchRefused{Reason: err.Error()})
		return "", false
	}
	why, known := s.mayPreflight(p.Harness, p.Permission)
	if known && why != nil {
		s.apply(r.Task, s.preflightRefusal(p.Harness, why))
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
			if _, p, perr := s.plan(s.view, e.ID); perr == nil {
				s.noteTaskStart(e.ID, p, s.Now())
			}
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
	now := s.now
	if now.IsZero() {
		now = s.Now()
	}
	l := task.Live{
		Shared: s.view.control.Shared,
		Now:    now,
		Meta:   s.view.taskMeta,
		Schedule: task.SchedulePolicy{
			AgingWindow: s.view.control.Schedule.AgingWindow,
			FairShare:   s.view.control.Schedule.FairShare,
		},
	}
	for _, r := range records {
		if !r.Running() {
			continue
		}
		run := s.running(r.Task, r.WaitsForPerson())
		run.LandedParts = slices.Clone(r.LandedParts)
		l.Running = append(l.Running, run)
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
