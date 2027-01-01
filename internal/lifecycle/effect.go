package lifecycle

import (
	"slices"
	"time"
)

// EffectKind names something that must happen outside the store.
type EffectKind string

// The effects. Launch, Stop and Cleanup work on the worktree and its sessions,
// CheckGates, Review, Publish, Land and Withdraw on the candidate.
const (
	Launch     EffectKind = "launch"   // create what is missing, stop the old session, start or resume
	Stop       EffectKind = "stop"     // end the session
	CheckGates EffectKind = "check"    // build the candidate and run gates and milestone checks
	Review     EffectKind = "review"   // run the end reviewer on the candidate
	Publish    EffectKind = "publish"  // build the candidate and show it to people
	Land       EffectKind = "land"     // hand the verified candidate over to the landing backend
	Withdraw   EffectKind = "withdraw" // make sure that nobody can merge it any more
	Cleanup    EffectKind = "clean up" // withdraw, end the sessions, remove worktree and branches
)

// Effect is asked for by a step and stays in the record until it is confirmed.
type Effect struct {
	Kind EffectKind `json:"kind"`
	// Run is the number of the present run, 0 while none was begun. A result
	// counts only while the record names its run. The number is unique in the
	// task, so it stands for the attempt and the intent too.
	Run int `json:"run,omitempty"`
	// NotBefore is the end of the wait after a failed try.
	NotBefore time.Time `json:"not_before,omitzero"`
	// Ref is the published candidate that Withdraw and Cleanup take back.
	Ref string `json:"ref,omitempty"`
	// Group is the shared PR group when the published candidate was grouped.
	Group string `json:"group,omitempty"`
	// Reason is why the last try failed.
	Reason string `json:"reason,omitempty"`
}

// ofWorktree reports whether the effect is one of the worktree and its
// sessions. There is at most one of these at a time.
func (k EffectKind) ofWorktree() bool { return k == Launch || k == Stop || k == Cleanup }

// Effect returns the effect of the given kind that is asked for.
func (r Record) Effect(k EffectKind) (Effect, bool) {
	i := r.effect(k)
	if i < 0 {
		return Effect{}, false
	}
	return r.Effects[i], true
}

func (r Record) effect(k EffectKind) int {
	return slices.IndexFunc(r.Effects, func(e Effect) bool { return e.Kind == k })
}

// Due returns the effects that may run at now. The next candidate waits for the
// withdrawal of the last one. An effect whose run was begun is among them,
// because only the caller knows whether that run still lives.
func (r Record) Due(now time.Time) []Effect {
	withdrawing := r.effect(Withdraw) >= 0
	return slices.DeleteFunc(slices.Clone(r.Effects), func(e Effect) bool {
		return now.Before(e.NotBefore) || e.Kind == Publish && withdrawing
	})
}

// drop takes back what was asked for.
func (r *Record) drop(kinds ...EffectKind) {
	r.Effects = slices.DeleteFunc(r.Effects, func(e Effect) bool { return slices.Contains(kinds, e.Kind) })
}

// ask adds an effect. It replaces the one that worked on the same thing, so the
// results of that one no longer count.
func (s *step) ask(e Effect) {
	s.r.Effects = slices.DeleteFunc(s.r.Effects, func(old Effect) bool {
		return old.Kind == e.Kind || old.Kind.ofWorktree() && e.Kind.ofWorktree()
	})
	s.r.Effects = append(s.r.Effects, e)
	s.asked = append(s.asked, e)
}

// askSession asks for a new session. What it must be told is in the messages.
// The launch itself waits for a slot and the harness, so the old session is
// stopped at once.
func (s *step) askSession() {
	r := s.r
	if r.Launched && r.Proven {
		r.Resume = r.Session
	}
	if s.in.Fresh || r.FreshNext || s.redesign() {
		r.Resume = Session{}
	}
	r.FreshNext = false
	if r.Launched || r.effect(Launch) >= 0 {
		s.ask(Effect{Kind: Stop}) // in place of the launch
	}
	r.Launched = false
	r.Refusal = Refused{}
}

// withdraw takes the candidate back. Only a candidate that was published
// (Ref != "") or had a Publish effect asked for (which may have pushed before
// recording Ref) needs a remote Withdraw; an unpublished candidate built during
// Checking is simply cleared. A withdrawal that is already asked for goes on.
// The longer waits between its tries belong to the next candidate that waited
// for it, and that one is given up here.
func (s *step) withdraw() {
	r := s.r
	hadPublish := r.effect(Publish) >= 0
	r.drop(Publish, CheckGates, Review, Land)
	r.RetryAfter = time.Time{}
	r.LandingPart = ""
	soon := s.f.Now.Add(s.f.Limits.Retry)
	if i := r.effect(Withdraw); i >= 0 && r.Effects[i].NotBefore.After(soon) {
		r.Effects[i].NotBefore = soon
	}
	if r.Candidate == nil {
		return
	}
	if (r.Candidate.Ref != "" || hadPublish) && r.effect(Withdraw) < 0 {
		s.ask(Effect{Kind: Withdraw, Ref: r.Candidate.Ref, Group: r.Candidate.Group})
	}
	r.Candidate = nil
}

// failed ends the run that reported a failure. The effect stays and runs again
// after wait.
func (s *step) failed(run int, reason string, wait time.Duration) {
	for i, e := range s.r.Effects {
		if e.Run == run && run != 0 {
			s.r.Effects[i].Run = 0
			s.r.Effects[i].NotBefore = s.f.Now.Add(wait)
			s.r.Effects[i].Reason = reason
		}
	}
}

// current reports whether run is the present run of the effect k.
func (r Record) current(k EffectKind, run int) bool {
	i := r.effect(k)
	return i >= 0 && run != 0 && r.Effects[i].Run == run
}
