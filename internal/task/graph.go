package task

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Graph holds the open tasks of one version of trunk and the needs between
// them.
type Graph struct {
	nodes []*node // sorted by id
	index map[string]int
}

// node is one open task.
type node struct {
	Task
	dir      string
	problems []Problem
	// open lists the open tasks that this one needs, sorted.
	open []string
	// dependents are the open tasks that need this one.
	dependents []int
	// unblocks counts the open tasks that need this one, also through others.
	unblocks int
}

// refuse adds a problem with the needs of the task.
func (n *node) refuse(rule, fix string) {
	n.problems = append(n.problems, Problem{File: n.dir + "/task.toml", Key: "needs", Rule: rule, Fix: fix})
}

// touchesReadable reports whether the file still says what the task touches. A
// task that has started had at least one glob.
func (n *node) touchesReadable() bool {
	return len(n.Touches) > 0 && !slices.ContainsFunc(n.problems, func(p Problem) bool { return p.Key == "touches" })
}

// NewGraph reads the folders of all open tasks and the files of all closed
// ones. A later folder replaces an earlier one with the same id, so a caller
// can lay new folders over those of trunk. An invalid task makes only itself
// and its dependents invalid.
func NewGraph(folders []Folder, closed []ClosedFile) *Graph {
	g := &Graph{index: map[string]int{}}
	latest := map[string]Folder{}
	for _, f := range folders {
		latest[f.ID()] = f
	}
	for _, f := range latest {
		t, problems := Parse(f)
		g.nodes = append(g.nodes, &node{Task: t, dir: f.Dir, problems: problems})
	}
	slices.SortFunc(g.nodes, func(a, b *node) int { return cmp.Compare(a.ID, b.ID) })
	for i, n := range g.nodes {
		g.index[n.ID] = i
	}
	files := map[string]ClosedFile{}
	for _, f := range closed {
		files[f.ID] = f
	}
	for i := range g.nodes {
		g.link(i, files)
	}
	for i := range g.nodes {
		g.measure(i)
	}
	g.spreadInvalid()
	return g
}

// Problems returns what is wrong with an open task.
func (g *Graph) Problems(id string) []Problem {
	if i, ok := g.index[id]; ok {
		return g.nodes[i].problems
	}
	return nil
}

// Task returns the open task with the given id.
func (g *Graph) Task(id string) (Task, bool) {
	if i, ok := g.index[id]; ok {
		return g.nodes[i].Task, true
	}
	return Task{}, false
}

// link checks the id and the needs of node i against the other tasks, and
// adds node i to the dependents of each open task that it needs.
func (g *Graph) link(i int, closed map[string]ClosedFile) {
	n := g.nodes[i]
	if file, ok := closed[n.ID]; ok {
		p := Problem{File: n.dir, Key: "id", Rule: fmt.Sprintf("%q already has a closing file", n.ID), Fix: "an id is never reused; rename the folder"}
		if _, unread := file.read(); unread != nil && unread.Fix == fixVersion {
			p.Rule, p.Fix = fmt.Sprintf("%q was reopened or approved by a newer spindle", n.ID), fixVersion
		}
		n.problems = append(n.problems, p)
	}
	for _, need := range slices.Compact(slices.Sorted(slices.Values(n.Needs))) {
		if strings.Contains(need, "/") {
			continue // refused by Parse
		}
		if j, ok := g.index[need]; ok {
			n.open = append(n.open, need)
			g.nodes[j].dependents = append(g.nodes[j].dependents, i)
			continue
		}
		file, ok := closed[need]
		if !ok {
			n.refuse(fmt.Sprintf("%q is no open or closed task", need), "add that task first, or remove the need")
			continue
		}
		n.checkClosed(file)
	}
}

// checkClosed refuses a need on a closed task that was not done.
func (n *node) checkClosed(file ClosedFile) {
	lines, p := file.read()
	switch {
	case p != nil:
		n.refuse(fmt.Sprintf("%q has a closing file that cannot be read (%s)", file.ID, p.What()), p.Fix)
	case lines[len(lines)-1].Outcome == Cancelled:
		n.refuse(fmt.Sprintf("%q was cancelled", file.ID), "remove the need, or name the task that replaces it")
	}
}

// measure counts the dependents of node i and refuses it when it is one of
// them, which means that it is in a cycle.
func (g *Graph) measure(i int) {
	n := g.nodes[i]
	reached, via := g.walk(i)
	n.unblocks = len(reached)
	if !slices.Contains(reached, i) {
		return
	}
	cycle := []string{n.ID}
	for j := via[i]; j != i; j = via[j] {
		cycle = append(cycle, g.nodes[j].ID)
	}
	cycle = append(cycle, n.ID)
	n.refuse("is in a cycle: "+strings.Join(cycle, " needs "), "remove one of these needs")
}

// walk returns the direct and indirect dependents of node i, nearest first,
// and for each one the need through which it was reached. Node i itself is
// among them only when it is in a cycle.
func (g *Graph) walk(i int) (reached, via []int) {
	via = slices.Repeat([]int{-1}, len(g.nodes))
	next := []int{i}
	for len(next) > 0 {
		from := next[0]
		next = next[1:]
		for _, d := range g.nodes[from].dependents {
			if via[d] < 0 {
				via[d] = from
				reached = append(reached, d)
				next = append(next, d)
			}
		}
	}
	return reached, via
}

// spreadInvalid makes the dependents of invalid tasks invalid. Each one names
// the invalid task that it needs.
func (g *Graph) spreadInvalid() {
	var next []int
	for i, n := range g.nodes {
		if len(n.problems) > 0 {
			next = append(next, i)
		}
	}
	for len(next) > 0 {
		n := g.nodes[next[0]]
		next = next[1:]
		for _, d := range n.dependents {
			if dep := g.nodes[d]; len(dep.problems) == 0 {
				dep.refuse(fmt.Sprintf("%q is invalid", n.ID), "repair "+n.dir+" first")
				next = append(next, d)
			}
		}
	}
}
