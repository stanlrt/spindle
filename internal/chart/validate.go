package chart

import (
	"fmt"
	"maps"
	"slices"
)

// Validate reports every problem in the spec, not only the first. A test
// helper and a check at package init both use it.
func Validate[C any](s Spec[C]) []error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	byID := make(map[string]State[C], len(s.States))
	roots, rootID := 0, ""
	for _, st := range s.States {
		if st.ID == "" {
			add("state with empty id")
			continue
		}
		if _, dup := byID[st.ID]; dup {
			add("duplicate state id %s", st.ID)
		} else {
			byID[st.ID] = st
		}
		if st.Parent == "" {
			roots++
			rootID = st.ID
		}
	}
	if roots != 1 {
		add("spec needs exactly one root state, has %d", roots)
	}

	checkAction := func(where string, a Action[C]) {
		if a.Name == "" {
			add("%s: unnamed action", where)
		} else if a.Fn == nil {
			add("%s: action %s has no function", where, a.Name)
		}
	}

	hasChild := map[string]bool{}
	for _, st := range s.States {
		if st.Parent != "" {
			hasChild[st.Parent] = true
		}
	}
	// The kernel's activity order, conflict order and the In() walks rely on
	// a parent being listed before its children.
	listed := map[string]int{}
	for i, st := range s.States {
		if st.ID != "" {
			if _, dup := listed[st.ID]; !dup {
				listed[st.ID] = i
			}
		}
	}

	for _, st := range s.States {
		if st.ID == "" {
			continue
		}
		if st.Parent != "" {
			p, ok := byID[st.Parent]
			switch {
			case !ok:
				add("state %s: unknown parent %s", st.ID, st.Parent)
			case p.Kind != Compound && p.Kind != Parallel:
				add("state %s: parent %s is %s, not compound or parallel", st.ID, st.Parent, p.Kind)
			}
			if pi, ok := listed[st.Parent]; ok && pi > listed[st.ID] {
				add("state %s is listed before its parent %s", st.ID, st.Parent)
			}
		}
		if st.Kind == Parallel && !hasChild[st.ID] {
			add("parallel state %s has no children", st.ID)
		}
		if st.Kind == Compound {
			init, ok := byID[st.Initial]
			switch {
			case st.Initial == "":
				add("compound state %s has no initial", st.ID)
			case !ok:
				add("state %s: unknown initial %s", st.ID, st.Initial)
			case init.Parent != st.ID:
				add("state %s: initial %s is not a child", st.ID, st.Initial)
			}
		}
		for _, a := range st.Entry {
			checkAction("state "+st.ID+" entry", a)
		}
		for _, a := range st.Exit {
			checkAction("state "+st.ID+" exit", a)
		}
		if st.Activity.Name != "" || st.Activity.Fn != nil {
			checkAction("state "+st.ID+" activity", st.Activity)
		}
	}

	type rowKey struct{ source, event string }
	unguarded := map[rowKey]int{}
	for _, t := range s.Transitions {
		if _, ok := byID[t.Source]; !ok {
			add("transition from unknown state %s", t.Source)
		}
		if _, ok := byID[t.Target]; !ok {
			add("transition %s on %q: unknown target %s", t.Source, t.Event, t.Target)
		}
		where := fmt.Sprintf("transition %s on %q", t.Source, t.Event)
		if t.Guard.Name != "" || t.Guard.Fn != nil {
			if t.Guard.Name == "" {
				add("%s: unnamed guard", where)
			} else if t.Guard.Fn == nil {
				add("%s: guard %s has no function", where, t.Guard.Name)
			}
		} else {
			unguarded[rowKey{t.Source, t.Event}]++
		}
		for _, a := range t.Actions {
			checkAction(where, a)
		}
	}
	for _, t := range s.Transitions {
		k := rowKey{t.Source, t.Event}
		if unguarded[k] > 1 {
			add("state %s: %d unguarded transitions on %q", k.source, unguarded[k], k.event)
			unguarded[k] = 0
		}
	}

	if roots == 1 {
		reach := reachable(byID, rootID, s.Transitions)
		for _, st := range s.States {
			if st.ID != "" && !reach[st.ID] {
				add("state %s: unreachable from root %s", st.ID, rootID)
			}
		}
	}

	for _, st := range s.States {
		if st.ID == "" || st.Kind != Atomic {
			continue
		}
		anc := ancestry(byID, st.ID)
		if !slices.ContainsFunc(s.Transitions, func(t Transition[C]) bool { return slices.Contains(anc, t.Source) }) {
			add("state %s: no outgoing transition in it or an ancestor", st.ID)
		}
	}

	for _, st := range s.States {
		if st.ID == "" || (st.Kind != Atomic && st.Kind != Final) {
			continue
		}
		anc := ancestry(byID, st.ID)
		for _, ev := range s.Events {
			if ev == "" {
				continue
			}
			covered := slices.ContainsFunc(s.Transitions, func(t Transition[C]) bool {
				return t.Event == ev && slices.Contains(anc, t.Source)
			})
			for _, a := range anc {
				if slices.Contains(s.Ignored[a], ev) {
					covered = true
				}
			}
			if !covered {
				add("state %s: event %s has no row or ignored entry", st.ID, ev)
			}
		}
	}

	for _, id := range slices.Sorted(maps.Keys(s.Ignored)) {
		if _, ok := byID[id]; !ok {
			add("ignored entry for unknown state %s", id)
		}
	}
	return errs
}

// ancestry returns id and its ancestors, nearest first. The walk is bounded,
// so a Parent cycle cannot loop.
func ancestry[C any](byID map[string]State[C], id string) []string {
	var out []string
	for x := id; x != "" && len(out) <= len(byID); x = byID[x].Parent {
		out = append(out, x)
	}
	return out
}

// reachable returns the states that some configuration can contain. Entering
// a state marks its ancestors and descends: a compound enters its Initial, a
// parallel enters every child. Rows fire from any reached source until no new
// state is reached.
func reachable[C any](byID map[string]State[C], root string, transitions []Transition[C]) map[string]bool {
	reach := map[string]bool{}
	descended := map[string]bool{}
	children := map[string][]string{}
	for id, st := range byID {
		if st.Parent != "" {
			children[st.Parent] = append(children[st.Parent], id)
		}
	}

	var enter func(id string)
	var descend func(id string)
	enter = func(id string) {
		if _, ok := byID[id]; ok {
			reach[id] = true
			descend(id)
		}
	}
	descend = func(id string) {
		if descended[id] {
			return
		}
		descended[id] = true
		switch byID[id].Kind {
		case Compound:
			enter(byID[id].Initial)
		case Parallel:
			for _, c := range children[id] {
				enter(c)
			}
		case Atomic, Final:
		}
	}
	fire := func(target string) {
		if _, ok := byID[target]; !ok {
			return
		}
		path := ancestry(byID, target)
		for _, x := range path {
			reach[x] = true
		}
		// Entering a region of a parallel ancestor enters its other regions too.
		for i := 1; i < len(path); i++ {
			if byID[path[i]].Kind != Parallel {
				continue
			}
			for _, c := range children[path[i]] {
				if c != path[i-1] {
					enter(c)
				}
			}
		}
		descend(target)
	}

	enter(root)
	for before := -1; before != len(reach)+len(descended); {
		before = len(reach) + len(descended)
		for _, t := range transitions {
			if reach[t.Source] {
				fire(t.Target)
			}
		}
	}
	return reach
}
