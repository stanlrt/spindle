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
		target := t.Target
		if target == "" {
			target = t.Source
		}
		fmt.Fprintf(&b, "%s -> %s", d2Path(t.Source), d2Path(target))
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

// d2Path quotes each segment of a dotted state id, so that D2 reads the id as
// a path into the nested containers and not as one key with dots in it.
func d2Path(id string) string {
	segs := strings.Split(id, ".")
	for i, s := range segs {
		segs[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(segs, ".")
}

// d2Label joins the event, the guard and the actions, one per line. Absent
// parts are left out. Double quotes are escaped for the quoted D2 label.
func d2Label[C any](t Transition[C]) string {
	var parts []string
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
