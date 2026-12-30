package dispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/session"
)

// looks holds what the slow reads found, until a pass uses it. There is one look
// at a time for the server, for each harness and for each worktree.
type looks struct {
	server    schedule
	harnesses map[string]*schedule
	preflight map[preflightKey]*preflight
	files     map[string]bool

	// asked is set once the server was asked for the first time. Until then trunk
	// may be long out of date, so no new task starts.
	asked bool
	// missing tracks the first Lookup (started after Publish returned) that
	// missed each published candidate. A pull request counts as closed only
	// after a second Lookup at least ClosedGap later also misses it and the
	// trunk fetch after the second still shows the task open.
	missing map[string]missingCandidate
	// rejected holds the candidate of each task confirmed closed without merge.
	rejected map[string]string
	seen     map[string]sighting
	// expired holds the attempt of each task whose lease ended without a change.
	expired map[string]int
	// fileErrors/fileNext/fileFailed track repeated git status failures during
	// lease expiry checks so a transient error never expires a healthy lease.
	fileErrors map[string]int
	fileNext   map[string]time.Time
	fileFailed map[string]string
	watched    map[string]watch
}

type missingCandidate struct {
	commit, ref string
	first       time.Time
}

type preflightKey struct {
	harness    string
	permission string
}

func newLooks() looks {
	return looks{
		harnesses: map[string]*schedule{}, preflight: map[preflightKey]*preflight{}, files: map[string]bool{},
		missing: map[string]missingCandidate{}, rejected: map[string]string{}, seen: map[string]sighting{}, expired: map[string]int{},
		fileErrors: map[string]int{}, fileNext: map[string]time.Time{}, fileFailed: map[string]string{},
		watched: map[string]watch{},
	}
}

// schedule keeps two looks at the same thing apart.
type schedule struct {
	busy bool
	next time.Time
}

// begin starts a look unless it is too early.
func (s *schedule) begin(now time.Time, every time.Duration) bool {
	if s.busy || now.Before(s.next) {
		return false
	}
	s.busy, s.next = true, now.Add(every)
	return true
}

// preflight is the last answer of a harness.
type preflight struct {
	busy bool
	at   time.Time
	err  error
}

// sighting is what a harness said about the session of an attempt.
type sighting struct {
	attempt int
	ref     session.Ref
	session.Observation
	at time.Time
}

// watch is what several sightings of one attempt say together. It is lost with
// the process, which only makes the next event later.
type watch struct {
	attempt int
	// resting is when the session was first seen idle or asking since it last
	// worked, missing when it was first not listed.
	resting, missing time.Time
}

// look starts a slow read. The loop calls what it returns.
func (s *server) look(limit time.Duration, read func(context.Context) func()) {
	s.looking++
	s.beside(func() func() {
		ctx, cancel := s.within(s.ctx, limit)
		defer cancel()
		report := read(ctx)
		return func() {
			s.looking--
			report()
		}
	})
}

// lookAtServer reads the published candidates and then trunk, in this order. So
// a candidate that was merged between the two is closed on trunk.
//
// A published pull request counts as closed without a merge only after two
// Lookup calls at least Limits.ClosedGap (default 1 minute) apart, both
// started after Publish returned, miss it and the trunk fetch after the second
// still shows the task as open.
func (s *server) lookAtServer(records []lifecycle.Record) {
	sch := &s.looks.server
	startedAt := s.Now()
	if !sch.begin(startedAt, s.Limits.Server) {
		return
	}
	type candidateCheck struct{ commit, ref string }
	// Only a candidate whose Publish returned before this Lookup started can be
	// counted as missing by it.
	asked := map[string]candidateCheck{}
	for _, r := range records {
		if r.State == lifecycle.MergeReady && r.Candidate != nil && r.Candidate.Ref != "" && !startedAt.Before(r.Candidate.PublishedAt) {
			asked[r.Task] = candidateCheck{commit: r.Candidate.Commit, ref: r.Candidate.Ref}
		}
	}
	// Drop stale miss records for tasks that are no longer waiting on the same candidate.
	for id, prev := range s.looks.missing {
		if cur, ok := asked[id]; !ok || cur.commit != prev.commit || cur.ref != prev.ref {
			delete(s.looks.missing, id)
		}
	}
	s.look(s.Limits.ServerRun, func(ctx context.Context) func() {
		published, lookupErr := map[string]land.Published(nil), error(nil)
		if len(asked) > 0 && s.publisher != nil {
			published, lookupErr = s.publisher.Lookup(ctx)
		}
		fetchErr := s.trunk.Fetch(ctx)
		return func() {
			sch.busy = false
			if fetchErr == nil {
				s.looks.asked = true
			}
			s.fault("candidates on the server", lookupErr)
			if fetchErr != nil && !s.looks.asked {
				s.fault("fetch trunk", fmt.Errorf("waits for the first answer of the server: %w", fetchErr))
			} else {
				s.fault("fetch trunk", fetchErr)
			}
			if lookupErr != nil || fetchErr != nil {
				return
			}
			for id, c := range asked {
				if _, ok := published[id]; ok {
					delete(s.looks.missing, id)
					continue
				}
				prev, had := s.looks.missing[id]
				if !had || prev.commit != c.commit || prev.ref != c.ref {
					s.looks.missing[id] = missingCandidate{commit: c.commit, ref: c.ref, first: startedAt}
					continue
				}
				if startedAt.Sub(prev.first) >= s.Limits.ClosedGap {
					s.looks.rejected[id] = c.commit
					delete(s.looks.missing, id)
				}
			}
		}
	})
}

// ref names the session of the present attempt.
func ref(r lifecycle.Record) session.Ref {
	return session.Ref{Harness: r.Session.Harness, ID: r.Session.ID, Dir: r.Worktree}
}

// lookAtSessions asks each harness for the sessions that matter.
func (s *server) lookAtSessions(records []lifecycle.Record) {
	wanted := map[string]map[session.Ref]lifecycle.Record{}
	for _, r := range records {
		_, stopping := r.Effect(lifecycle.Stop)
		if !r.Running() || !r.Launched || r.Session.ID == "" || stopping {
			continue
		}
		name := r.Session.Harness
		if wanted[name] == nil {
			wanted[name] = map[session.Ref]lifecycle.Record{}
		}
		wanted[name][ref(r)] = r
	}
	for name, tasks := range wanted {
		sch := s.looks.harnesses[name]
		if sch == nil {
			sch = &schedule{}
			s.looks.harnesses[name] = sch
		}
		now := s.Now()
		h, err := s.harness(name)
		s.fault("harness "+name, err)
		if err != nil || !sch.begin(now, s.Limits.Poll) {
			continue
		}
		var refs []session.Ref
		for r := range tasks {
			refs = append(refs, r)
		}
		s.look(s.Limits.Look, func(ctx context.Context) func() {
			got, err := h.Observe(ctx, refs)
			return func() {
				sch.busy = false
				// A failed poll is no observation.
				if s.fault("sessions of "+name, err); err != nil {
					return
				}
				for ref, o := range got {
					if r, ok := tasks[ref]; ok {
						s.looks.seen[r.Task] = sighting{attempt: r.Attempt, ref: ref, Observation: o, at: now}
					}
				}
			}
		})
	}
}

// mayPreflight tells what the harness says about new sessions. ok is false while
// no answer is fresh. A later pass gets it then.
func (s *server) mayPreflight(name, permission string) (why error, ok bool) {
	key := preflightKey{harness: name, permission: permission}
	p := s.looks.preflight[key]
	if p == nil {
		p = &preflight{}
		s.looks.preflight[key] = p
	}
	if now := s.Now(); !p.at.IsZero() && now.Before(p.at.Add(s.Limits.Retry)) {
		return p.err, true
	}
	if p.busy {
		return nil, false
	}
	h, err := s.harness(name)
	if err != nil {
		return err, true
	}
	p.busy = true
	s.look(s.Limits.Look, func(ctx context.Context) func() {
		var err error
		if pp, ok := h.(session.PermissionPreflighter); ok {
			err = pp.PreflightPermission(ctx, s.main, permission)
		} else {
			err = h.Preflight(ctx, s.main)
		}
		if late(ctx) {
			err = fmt.Errorf("%s did not say within %s whether it can start sessions", name, s.Limits.Look)
		}
		return func() { p.busy, p.at, p.err = false, s.Now(), err }
	})
	return nil, false
}

// fileErrorLimit is how many consecutive git status errors in a worktree
// block the task instead of retrying.
const fileErrorLimit = 3

// lookAtFiles finds out whether a session whose lease has ended still changes
// files. A failed look is no observation and retries after Retry.
func (s *server) lookAtFiles(r lifecycle.Record) {
	if s.looks.files[r.Task] || s.Now().Before(s.looks.fileNext[r.Task]) {
		return
	}
	s.looks.files[r.Task] = true
	s.look(s.Limits.Look, func(ctx context.Context) func() {
		newest, err := newestChange(ctx, r.Worktree)
		return func() {
			delete(s.looks.files, r.Task)
			s.fault("files of "+r.Task, err)
			if err != nil {
				s.looks.fileNext[r.Task] = s.Now().Add(s.Limits.Retry)
				if s.looks.fileErrors[r.Task]++; s.looks.fileErrors[r.Task] >= fileErrorLimit {
					s.looks.fileFailed[r.Task] = err.Error()
					delete(s.looks.fileErrors, r.Task)
				}
				return
			}
			delete(s.looks.fileErrors, r.Task)
			delete(s.looks.fileNext, r.Task)
			if newest.After(r.Lease.Renewed) {
				s.apply(r.Task, lifecycle.Progress{})
			} else {
				s.looks.expired[r.Task] = r.Attempt
			}
		}
	})
}
