package chart

import (
	"fmt"
	"strings"
)

// D2 renders a spec as a D2 diagram (S17, D2). Compound and parallel states
// are nested containers, and the regions of a parallel state are dashed. Each
// transition is one edge in spec order, labelled with its event, then its
// guard and its actions, one part per line. The output is deterministic.
func D2[C any](s Spec[C]) string {
	byID := make(map[string]State[C], len(s.States))
	kids := map[string][]State[C]{}
	var roots []State[C]
	for _, st := range s.States {
		byID[st.ID] = st
		if st.Parent == "" {
			roots = append(roots, st)
		} else {
			kids[st.Parent] = append(kids[st.Parent], st)
		}
	}

	var b strings.Builder
	b.WriteString("vars: {d2-config: {layout-engine: tala; pad: 10}}\n\ndirection: right\n\n")
	for _, st := range roots {
		writeD2Node(&b, st, byID, kids, 0)
	}
	if len(s.Transitions) > 0 {
		b.WriteString("\n")
	}
	for _, t := range s.Transitions {
		fmt.Fprintf(&b, "%s -> %s", d2PathOf(t.Source, byID), d2PathOf(t.Target, byID))
		if label := d2Label(t); label != "" {
			fmt.Fprintf(&b, ": \"%s\"", label)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// writeD2Node writes a state and, nested inside it, its children. A region
// of a parallel state carries the dashed style.
func writeD2Node[C any](b *strings.Builder, st State[C], byID map[string]State[C], kids map[string][]State[C], depth int) {
	indent := strings.Repeat("  ", depth)
	region := false
	if p, ok := byID[st.Parent]; ok && st.Parent != "" && p.Kind == Parallel {
		region = true
	}
	children := kids[st.ID]
	name := fmt.Sprintf("%q", localName(st))
	if !region && len(children) == 0 {
		fmt.Fprintf(b, "%s%s\n", indent, name)
		return
	}
	fmt.Fprintf(b, "%s%s: {\n", indent, name)
	if region {
		fmt.Fprintf(b, "%s  style.stroke-dash: 2\n", indent)
	}
	for _, c := range children {
		writeD2Node(b, c, byID, kids, depth+1)
	}
	fmt.Fprintf(b, "%s}\n", indent)
}

// localName is the last segment of a state id: the id without its parent's
// dotted prefix.
func localName[C any](st State[C]) string {
	if st.Parent == "" {
		return st.ID
	}
	return strings.TrimPrefix(st.ID, st.Parent+".")
}

// d2PathOf returns the D2 path of state id along its parent chain: the path
// of the parent, then the quoted local name writeD2Node gives the state, so an
// edge reaches the container the state is drawn in. An unknown id is a path
// of its own (Validate refuses such a transition).
func d2PathOf[C any](id string, byID map[string]State[C]) string {
	st, ok := byID[id]
	switch {
	case !ok:
		return fmt.Sprintf("%q", id)
	case st.Parent == "":
		return fmt.Sprintf("%q", st.ID)
	}
	return d2PathOf(st.Parent, byID) + "." + fmt.Sprintf("%q", localName(st))
}

// d2Label joins the event, the guard and the actions, one per line. Absent
// parts are left out. Double quotes are escaped for the quoted D2 label.
func d2Label[C any](t Transition[C]) string {
	var parts []string
	if t.Internal {
		// An internal row runs its actions without exit or entry: drawn as
		// a self-loop, it says so, not as an external transition.
		parts = append(parts, "internal")
	}
	if t.Event != "" {
		parts = append(parts, t.Event)
	}
	if t.Guard.Name != "" {
		parts = append(parts, "["+t.Guard.Name+"]")
	}
	if len(t.Actions) > 0 {
		names := make([]string, len(t.Actions))
		for i, a := range t.Actions {
			names[i] = a.Name
		}
		parts = append(parts, "/ "+strings.Join(names, ", "))
	}
	return strings.ReplaceAll(strings.Join(parts, `\n`), `"`, `\"`)
}
