package dispatch

import (
	"context"
	"errors"
	"time"

	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/trunk"
)

// line is one of the two lines of effects of a task: that of its worktree and
// sessions, and that of its candidate. In each line one run ends before the next
// one starts.
type line struct {
	task      string
	candidate bool
}

// linesOf returns the lines that an effect needs for itself.
func linesOf(id string, k lifecycle.EffectKind) []line {
	switch k {
	case lifecycle.Launch, lifecycle.Stop:
		return []line{{id, false}}
	case lifecycle.CheckGates, lifecycle.Review, lifecycle.Publish, lifecycle.Land, lifecycle.Withdraw:
		return []line{{id, true}}
	case lifecycle.Cleanup:
	}
	return []line{{id, false}, {id, true}}
}

// run is an effect at work.
type run struct {
	effect lifecycle.EffectKind
	number int
	cancel context.CancelFunc
	// batch marks a shared multi-task SubmitBatch run so one sibling closing
	// as Done mid-bisection does not cancel the remaining siblings.
	batch bool
}

// endedRun is a run that ended without a report. It is repeated, but not at once.
type endedRun struct {
	number int
	again  time.Time
}

// alive reports whether this process still does the run that e names.
func (s *server) alive(id string, e lifecycle.Effect) bool {
	run := s.runs[linesOf(id, e.Kind)[0]]
	return run != nil && run.effect == e.Kind && run.number == e.Run
}

// startEffects ends the runs that no record names any more, and starts what is
// due. The end of a run wakes the loop, so the next one of its line follows.
func (s *server) startEffects() {
	records := map[string]lifecycle.Record{}
	for _, r := range s.records() {
		records[r.Task] = r
	}
	for l, run := range s.runs {
		rec := records[l.task]
		if e, ok := rec.Effect(run.effect); !ok || e.Run != run.number {
			if run.batch && rec.State == lifecycle.Done {
				continue
			}
			run.cancel()
		}
	}
	for _, r := range records {
		for _, e := range r.Due(s.Now()) {
			s.start(r.Task, e)
		}
	}
}

func (s *server) start(id string, e lifecycle.Effect) {
	if e.Kind == lifecycle.Publish {
		if s.publisher == nil {
			return
		}
		// When a landing backend is configured and the task is already allowed
		// to land automatically (e.g. just queued behind a lane), skip opening
		// a spurious pull request that would immediately be abandoned.
		if s.backend != nil {
			if rec, err := s.store.Record(id); err == nil && rec.State == lifecycle.MergeReady {
				if allowed, _, _ := s.isAllowedToLand(rec); allowed {
					return
				}
			}
		}
	}
	lines := linesOf(id, e.Kind)
	for _, l := range lines {
		if s.runs[l] != nil {
			return
		}
	}
	if old := s.ended[lines[0]]; e.Run != 0 && old.number == e.Run && s.Now().Before(old.again) {
		return
	}
	res, ok := s.apply(id, lifecycle.Begin{Kind: e.Kind})
	begun, asked := res.Record.Effect(e.Kind)
	if !ok || !asked || begun.Run == e.Run {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	r := &run{effect: e.Kind, number: begun.Run, cancel: cancel}
	for _, l := range lines {
		s.runs[l] = r
	}
	if e.Kind == lifecycle.Launch {
		s.launches[id] = r.number
	}
	j := &job{
		Repo:              s.Repo,
		trunk:             s.trunk,
		publisher:         s.publisher,
		backend:           s.backend,
		customBatchVerify: s.customBatchVerify,
		view:              s.view,
		record:            res.Record,
		effect:            begun,
	}
	s.beside(func() func() {
		reported, published, retrySoon := j.do(ctx)
		return func() {
			cancel()
			for _, l := range lines {
				delete(s.runs, l)
			}
			if !reported && !retrySoon {
				s.ended[lines[0]] = endedRun{number: r.number, again: s.Now().Add(s.Limits.Retry)}
			}
			if (e.Kind == lifecycle.Publish && published) || e.Kind == lifecycle.Land {
				s.looks.server.next = time.Time{}
			}
		}
	})
}

// job is what one run works with. It has the record as Begin left it.
type job struct {
	*Repo
	trunk             *trunk.Trunk
	publisher         land.Publisher
	backend           land.Backend
	customBatchVerify bool
	view              *view
	record            lifecycle.Record
	effect            lifecycle.Effect
	// retrySoon asks the loop to retry an unreported run on the next pass
	// without waiting Limits.Retry (e.g. when a spec change raced with Launch).
	retrySoon bool
	// published is set when tryPublishGroup already persisted
	// lifecycle.Published while holding the group lock.
	published bool
}

// do does the effect and applies its report. reported is false when there is
// none, because the run was given up or could not find out what happened.
func (j *job) do(ctx context.Context) (reported, published, retrySoon bool) {
	var report []lifecycle.Change
	switch j.effect.Kind {
	case lifecycle.Launch:
		report = j.launch(ctx)
	case lifecycle.Stop:
		report = j.stop(ctx)
	case lifecycle.CheckGates:
		report = j.check(ctx)
	case lifecycle.Review:
		report = j.review(ctx)
	case lifecycle.Publish:
		report = j.publish(ctx)
	case lifecycle.Land:
		report = j.land(ctx)
	case lifecycle.Withdraw:
		report = j.withdraw(ctx)
	case lifecycle.Cleanup:
		report = j.cleanUp(ctx)
	}
	for _, c := range report {
		// The failures of a run that was given up say nothing.
		if ctx.Err() != nil && !succeeded(c) {
			continue
		}
		if _, ok := j.apply(c); ok {
			_, isPub := c.(lifecycle.Published)
			return true, isPub, false
		}
	}
	if j.published {
		return true, true, false
	}
	return false, false, j.retrySoon
}

func succeeded(c lifecycle.Change) bool {
	switch c.(type) {
	case lifecycle.Started, lifecycle.Finished, lifecycle.Published, lifecycle.CleanedUp:
		return true
	}
	return false
}

// apply steps the record. ok is false when the change does not count, and then
// the run has nothing more to do.
func (j *job) apply(c lifecycle.Change) (lifecycle.Result, bool) {
	res, err := j.store.Apply(j.record.Task, c)
	if noLine := (*lifecycle.LogError)(nil); errors.As(err, &noLine) {
		j.Log(err.Error())
		err = nil
	}
	if err != nil {
		j.Log("task " + j.record.Task + ": " + err.Error())
	}
	ok := err == nil && res.Dropped == ""
	if ok {
		tctx, tcancel := context.WithTimeout(context.Background(), 5*time.Second)
		j.emitTelemetryIfTerminal(tctx, j.trunk, j.view, nil, res.From, res.PrevStep, res.Record)
		tcancel()
	}
	return res, ok
}

// outside makes one call that leaves the store. Every such call of an effect
// goes through here, so that the crash test can end the process around each.
func (j *job) outside(name string, call func() error) error {
	point := string(j.effect.Kind) + ": " + name
	j.probe("before " + point)
	err := call()
	j.probe("after " + point)
	return err
}
