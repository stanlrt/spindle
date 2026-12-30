package dispatch

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/stanlrt/spindle/internal/session"
)

// childStopConfig holds the timings for ending leftover background children of
// stopped sessions. Zero fields use the platform defaults.
type childStopConfig struct {
	settle    time.Duration
	termGrace time.Duration
	killGrace time.Duration
	poll      time.Duration
}

// namedHarness pairs a harness's registered name with its adapter so groups can
// be keyed by name rather than comparing session.Harness interfaces.
type namedHarness struct {
	name    string
	harness session.Harness
}

// sessionGroup is one harness and the non-empty session IDs whose leftover
// background child processes must be ended.
type sessionGroup struct {
	harness session.Harness
	ids     map[string]struct{}
}

// sessionGroups collects all non-terminal session IDs known for this task and
// worktree, grouped by harness, so leftover background children can be ended.
func (j *job) sessionGroups(
	dir string,
	last attempt,
	harnesses []namedHarness,
	stopped map[session.Ref]namedHarness,
	terminal map[session.Ref]busyError,
) []sessionGroup {
	terminalIDs := make(map[string]struct{}, len(terminal))
	for ref := range terminal {
		if ref.ID != "" {
			terminalIDs[ref.ID] = struct{}{}
		}
	}
	byName := map[string]*sessionGroup{}
	add := func(name string, h session.Harness, id string) {
		if h == nil || id == "" {
			return
		}
		if _, isTerm := terminalIDs[id]; isTerm {
			return
		}
		g := byName[name]
		if g == nil {
			g = &sessionGroup{harness: h, ids: map[string]struct{}{}}
			byName[name] = g
		}
		g.ids[id] = struct{}{}
	}
	addByName := func(name, id string) {
		if id == "" {
			return
		}
		if name != "" {
			if h, err := j.harness(name); err == nil {
				add(name, h, id)
				return
			}
		}
		for _, nh := range harnesses {
			add(nh.name, nh.harness, id)
		}
	}

	r := j.record
	addByName(cmp.Or(r.Session.Harness, r.Harness), r.Session.ID)
	addByName(cmp.Or(r.Resume.Harness, r.Harness), r.Resume.ID)
	addByName(cmp.Or(last.Harness, r.Harness), last.Session)
	for ref, nh := range stopped {
		add(cmp.Or(nh.name, ref.Harness, r.Harness), nh.harness, ref.ID)
	}
	if dir != "" && exists(dir) {
		if sessions, err := readAllProofSessions(dir); err == nil {
			for _, id := range sessions {
				for _, nh := range harnesses {
					add(nh.name, nh.harness, id)
				}
			}
		}
	}

	out := make([]sessionGroup, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		out = append(out, *byName[name])
	}
	return out
}

// endWorktreeChildren verifies that no live or terminal sessions remain in dir
// and ends leftover background child processes before worktree inspection or
// removal.
func (j *job) endWorktreeChildren(ctx context.Context, dir string) error {
	err := j.stopWorktreeSessions(ctx, dir, false, false)
	if errors.Is(err, errNoReport) && ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}
