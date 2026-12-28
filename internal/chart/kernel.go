package chart

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// maxMicrosteps bounds one macrostep (S17.1).
const maxMicrosteps = 64

// raiser is implemented by a context whose actions raise internal events.
// TakeRaised returns the raised events in raise order and clears the list.
type raiser interface{ TakeRaised() []string }

// Machine runs a validated Spec. It holds only indexes built by New; the
// configuration and the context belong to the caller of each call.
type Machine[C any] struct {
	spec     Spec[C]
	byID     map[string]State[C]
	order    map[string]int
	children map[string][]string
	rows     map[string][]int
	root     string
}

// New validates the spec and builds a machine. The error joins every
// validation problem.
func New[C any](s Spec[C]) (*Machine[C], error) {
	if errs := Validate(s); len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	s.States = slices.Clone(s.States)
	s.Transitions = slices.Clone(s.Transitions)
	m := &Machine[C]{
		spec:     s,
		byID:     make(map[string]State[C], len(s.States)),
		order:    make(map[string]int, len(s.States)),
		children: map[string][]string{},
		rows:     map[string][]int{},
	}
	for i, st := range s.States {
		m.byID[st.ID] = st
		m.order[st.ID] = i
		if st.Parent == "" {
			m.root = st.ID
		} else {
			m.children[st.Parent] = append(m.children[st.Parent], st.ID)
		}
	}
	for i, t := range s.Transitions {
		m.rows[t.Source] = append(m.rows[t.Source], i)
	}
	return m, nil
}

// In reports whether state or one of its descendants is in the configuration.
// State ids are dotted paths, so a descendant has the prefix state + ".".
func In(cfg []string, state string) bool {
	return slices.ContainsFunc(cfg, func(s string) bool {
		return s == state || strings.HasPrefix(s, state+".")
	})
}

// Initial enters the root, running the entry actions of every state entered
// like any other entry, and returns the configuration.
//
// The entry actions Initial runs must raise no events: nothing would process
// them, so Initial panics when a context raises one.
func (m *Machine[C]) Initial(ctx C) []string {
	active := map[string]bool{}
	var trace []string
	m.enter(m.root, nil, func(st State[C]) {
		active[st.ID] = true
		runActions(st.Entry, ctx, &trace)
	})
	if rz, ok := any(ctx).(raiser); ok {
		if raised := rz.TakeRaised(); len(raised) > 0 {
			panic(fmt.Sprintf("chart: Initial raised %v; the entry actions of the initial configuration must raise no events", raised))
		}
	}
	return m.leaves(active)
}

// Activities runs the activity of every active state, root first, in
// document order. A cfg with an unknown or non-atomic state is an error and
// runs nothing.
func (m *Machine[C]) Activities(cfg []string, ctx C) error {
	active, err := m.activeSet(cfg)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(active))
	for id := range active {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int { return m.order[a] - m.order[b] })
	for _, id := range ids {
		act := m.byID[id].Activity
		if act.Fn != nil {
			act.Fn(ctx)
		}
	}
	return nil
}

// Step runs one macrostep (S17.1) and returns the new configuration and the
// trace of microsteps, exits, actions and entries. Event "" runs only the
// completion transitions. An event with no enabled transition leaves the
// configuration unchanged. After the external event, completion transitions
// run first, then raised events in raise order, until none is enabled.
func (m *Machine[C]) Step(cfg []string, event string, ctx C) (next []string, trace []string, err error) {
	active, err := m.activeSet(cfg)
	if err != nil {
		return nil, nil, err
	}
	trace = []string{}
	var queue []string
	count := 0
	rz, _ := any(ctx).(raiser)
	micro := func(ev string) (bool, error) {
		fired, err := m.microstep(active, ev, ctx, &trace, &count)
		if rz != nil {
			queue = append(queue, rz.TakeRaised()...)
		}
		return fired, err
	}
	if event != "" {
		if _, err := micro(event); err != nil {
			return nil, trace, err
		}
	}
	for {
		fired, err := micro("")
		if err != nil {
			return nil, trace, err
		}
		if fired {
			continue
		}
		if len(queue) == 0 {
			break
		}
		ev := queue[0]
		queue = queue[1:]
		if _, err := micro(ev); err != nil {
			return nil, trace, err
		}
	}
	return m.leaves(active), trace, nil
}

// plan is how one selected transition changes the active set. exits is
// computed against the active set at the start of the microstep.
type plan struct {
	idx      int
	exits    map[string]bool
	entry    string   // state whose entry starts the enter walk; "" for none
	path     []string // ids below entry on the way to the target
	skipSelf bool     // enter below entry without running entry itself
}

func (m *Machine[C]) microstep(active map[string]bool, event string, ctx C, trace *[]string, count *int) (bool, error) {
	plans := m.resolve(active, m.selectRows(active, event, ctx))
	if len(plans) == 0 {
		return false, nil
	}
	*count++
	if *count > maxMicrosteps {
		return false, fmt.Errorf("chart: more than %d microsteps in one macrostep; trace: %s",
			maxMicrosteps, strings.Join(*trace, " | "))
	}
	for _, p := range plans {
		m.fire(p, active, ctx, event, trace)
	}
	return true, nil
}

// Enabled returns the rows that Step would fire first for event, in firing
// order, and changes nothing. No row means that Step would ignore the event, so
// a caller can refuse it. Event "" asks for the completion rows.
func (m *Machine[C]) Enabled(cfg []string, event string, ctx C) ([]Transition[C], error) {
	active, err := m.activeSet(cfg)
	if err != nil {
		return nil, err
	}
	var rows []Transition[C]
	for _, p := range m.resolve(active, m.selectRows(active, event, ctx)) {
		rows = append(rows, m.spec.Transitions[p.idx])
	}
	return rows, nil
}

// resolve drops the picked rows that lose a conflict and returns the plans of
// the others in firing order.
func (m *Machine[C]) resolve(active map[string]bool, picked []int) []plan {
	// Conflicts follow SCXML: of two rows whose exit sets overlap, the one
	// whose source is a descendant of the other's source wins (inner wins,
	// D2); between unrelated sources the earlier in document order wins.
	var plans []plan
	for _, ti := range picked {
		cand := m.plan(ti, active)
		loses := false
		var drop []int
		for i, k := range plans {
			if !overlaps(cand.exits, k.exits) {
				continue
			}
			cs, ks := m.spec.Transitions[cand.idx].Source, m.spec.Transitions[k.idx].Source
			if cs != ks && m.within(cs, ks) {
				drop = append(drop, i)
			} else {
				loses = true
				break
			}
		}
		if loses {
			continue
		}
		for j := len(drop) - 1; j >= 0; j-- {
			plans = slices.Delete(plans, drop[j], drop[j]+1)
		}
		plans = append(plans, cand)
	}
	// Fire in the document order of the source states.
	slices.SortStableFunc(plans, func(a, b plan) int {
		sa, sb := m.order[m.spec.Transitions[a.idx].Source], m.order[m.spec.Transitions[b.idx].Source]
		if sa != sb {
			return sa - sb
		}
		return a.idx - b.idx
	})
	return plans
}

// selectRows returns the selected transition indexes: each active leaf takes
// the first enabled row from itself up to the root; results are ordered by
// the document order of the source state, then of the row. Every guard is
// evaluated here, before any action runs.
func (m *Machine[C]) selectRows(active map[string]bool, event string, ctx C) []int {
	enabled := map[int]bool{}
	picked := map[int]bool{}
	for _, leaf := range m.leaves(active) {
	walk:
		for _, st := range m.ancestors(leaf) {
			for _, ti := range m.rows[st] {
				t := m.spec.Transitions[ti]
				if t.Event != event {
					continue
				}
				ok, seen := enabled[ti]
				if !seen {
					ok = t.Guard.Fn == nil || t.Guard.Fn(ctx)
					enabled[ti] = ok
				}
				if ok {
					picked[ti] = true
					break walk
				}
			}
		}
	}
	out := make([]int, 0, len(picked))
	for ti := range picked {
		out = append(out, ti)
	}
	slices.SortFunc(out, func(a, b int) int {
		sa, sb := m.order[m.spec.Transitions[a].Source], m.order[m.spec.Transitions[b].Source]
		if sa != sb {
			return sa - sb
		}
		return a - b
	})
	return out
}

// plan works out the exit set and the entry walk of one transition.
func (m *Machine[C]) plan(ti int, active map[string]bool) plan {
	t := m.spec.Transitions[ti]
	p := plan{idx: ti, exits: map[string]bool{}}
	if t.Internal {
		return p
	}
	srcA, tgtA := m.ancestors(t.Source), m.ancestors(t.Target)
	exitRoot := ""
	switch {
	case t.Source == t.Target || slices.Contains(srcA, t.Target):
		// Self-transition, or the target is an ancestor of the source:
		// leave up to and re-enter the target.
		exitRoot = t.Target
		p.entry = t.Target
	case slices.Contains(tgtA, t.Source):
		// The target is a descendant: the source stays; its active
		// descendants leave and the walk enters below the source.
		for s := range active {
			if s != t.Source && m.within(s, t.Source) {
				p.exits[s] = true
			}
		}
		p.entry = t.Source
		p.skipSelf = true
		p.path = pathDown(tgtA, t.Source)
		return p
	default:
		// Leave the child of the nearest common compound ancestor that
		// holds the source, enter the one that holds the target. With no
		// compound ancestor in common (the root is parallel) the whole
		// chart leaves and re-enters.
		d := ""
		for _, a := range srcA[1:] {
			if m.byID[a].Kind == Compound && slices.Contains(tgtA, a) {
				d = a
				break
			}
		}
		if d == "" {
			exitRoot, p.entry = m.root, m.root
		} else {
			exitRoot = srcA[slices.Index(srcA, d)-1]
			p.entry = tgtA[slices.Index(tgtA, d)-1]
		}
	}
	for s := range active {
		if m.within(s, exitRoot) {
			p.exits[s] = true
		}
	}
	p.path = pathDown(tgtA, p.entry)
	return p
}

// pathDown returns the ids strictly below from on the way to the state whose
// ancestry (nearest first) is anc.
func pathDown(anc []string, from string) []string {
	i := slices.Index(anc, from)
	if i <= 0 {
		return nil
	}
	out := slices.Clone(anc[:i])
	slices.Reverse(out)
	return out
}

// fire exits deepest first, runs the transition actions, then enters.
func (m *Machine[C]) fire(p plan, active map[string]bool, ctx C, event string, trace *[]string) {
	t := m.spec.Transitions[p.idx]
	label, target := event, t.Target
	if label == "" {
		label = "(completion)"
	}
	if t.Internal {
		target = "(internal)"
	}
	*trace = append(*trace, fmt.Sprintf("%s -%s-> %s", t.Source, label, target))

	exits := sortedKeys(p.exits)
	slices.SortFunc(exits, func(a, b string) int {
		if da, db := len(m.ancestors(a)), len(m.ancestors(b)); da != db {
			return db - da
		}
		return m.order[b] - m.order[a]
	})
	for _, id := range exits {
		*trace = append(*trace, "exit "+id)
		runActions(m.byID[id].Exit, ctx, trace)
		delete(active, id)
	}
	runActions(t.Actions, ctx, trace)
	if t.Internal {
		return
	}
	visit := func(st State[C]) {
		active[st.ID] = true
		*trace = append(*trace, "enter "+st.ID)
		runActions(st.Entry, ctx, trace)
	}
	if p.skipSelf {
		m.enterBelow(p.entry, p.path, visit)
		return
	}
	m.enter(p.entry, p.path, visit)
}

func runActions[C any](acts []Action[C], ctx C, trace *[]string) {
	for _, a := range acts {
		*trace = append(*trace, "do "+a.Name)
		a.Fn(ctx)
	}
}

// enter visits id, then everything below it: path names the states on the way
// to the target; the rest enter their default (initial) children.
func (m *Machine[C]) enter(id string, path []string, visit func(State[C])) {
	visit(m.byID[id])
	m.enterBelow(id, path, visit)
}

func (m *Machine[C]) enterBelow(id string, path []string, visit func(State[C])) {
	next := ""
	if len(path) > 0 {
		next = path[0]
	}
	switch st := m.byID[id]; st.Kind {
	case Compound:
		if next != "" {
			m.enter(next, path[1:], visit)
		} else {
			m.enter(st.Initial, nil, visit)
		}
	case Parallel:
		for _, c := range m.children[id] {
			if c == next {
				m.enter(c, path[1:], visit)
			} else {
				m.enter(c, nil, visit)
			}
		}
	case Atomic, Final:
	}
}

// activeSet returns the active states: each configured leaf and its ancestors.
func (m *Machine[C]) activeSet(cfg []string) (map[string]bool, error) {
	active := map[string]bool{}
	for _, id := range cfg {
		st, ok := m.byID[id]
		if !ok {
			return nil, fmt.Errorf("chart: configuration has unknown state %s", id)
		}
		if st.Kind != Atomic && st.Kind != Final {
			return nil, fmt.Errorf("chart: configuration has non-atomic state %s", id)
		}
		for _, a := range m.ancestors(id) {
			active[a] = true
		}
	}
	return active, nil
}

// leaves returns the sorted active atomic and final states.
func (m *Machine[C]) leaves(active map[string]bool) []string {
	out := []string{}
	for id := range active {
		if k := m.byID[id].Kind; k == Atomic || k == Final {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// ancestors returns id and its ancestors, nearest first.
func (m *Machine[C]) ancestors(id string) []string {
	return ancestry(m.byID, id)
}

// within reports whether id is root or a descendant of it.
func (m *Machine[C]) within(id, root string) bool {
	return slices.Contains(m.ancestors(id), root)
}

func overlaps(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
