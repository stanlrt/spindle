package fuzz

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
)

// Pool is the set of file names scenarios draw leaf files from.
var Pool = []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}

// ConfigText is the repo config every fuzz run writes.
const ConfigText = "[gates]\nalways = [{ name = \"lint\", cmd = \"true\" }]\n"

// maxDeclared is the most files one leaf may declare after Declare.
const maxDeclared = 3

// TaskSpec is one leaf of a scenario.
type TaskSpec struct {
	ID       model.TaskID
	Files    []string
	Produces []string
	Consumes []string
	Risk     []model.RiskTag
}

// Scenario is a generated two-level plan: leaves "<p>.<n>" under implied
// parents "<p>".
type Scenario struct {
	Type   model.ChangeType
	Slug   string
	Leaves []TaskSpec
}

// parentOf returns the parent id of a leaf id such as "2.1".
func parentOf(id model.TaskID) string {
	p, _, _ := strings.Cut(string(id), ".")
	return p
}

// GenScenario draws a scenario of at most maxLeaves leaves from src. A
// plan needs a leaf, so maxLeaves below 1 counts as 1.
func GenScenario(src *Source, maxLeaves int) Scenario {
	maxLeaves = max(maxLeaves, 1)
	sc := Scenario{Type: model.ChangeTest, Slug: "fuzz-run"}
	parents := 1 + src.Intn(2)
	for p := 1; p <= parents && len(sc.Leaves) < maxLeaves; p++ {
		n := 1 + src.Intn(2)
		var siblings []TaskSpec
		for k := 1; k <= n && len(sc.Leaves) < maxLeaves; k++ {
			idx := len(sc.Leaves)
			spec := TaskSpec{ID: model.TaskID(fmt.Sprintf("%d.%d", p, k)), Risk: []model.RiskTag{}}

			free := freeFiles(siblings, nil)
			first := free[src.Intn(len(free))]
			spec.Files = []string{first}
			if src.Chance(40) {
				if free = freeFiles(siblings, spec.Files); len(free) > 0 {
					spec.Files = append(spec.Files, free[src.Intn(len(free))])
				}
			}
			if src.Chance(30) {
				spec.Produces = []string{fmt.Sprintf("pkg.F%d", idx+1)}
			}
			if src.Chance(30) {
				var earlier []string
				for _, l := range sc.Leaves {
					earlier = append(earlier, l.Produces...)
				}
				if len(earlier) > 0 {
					spec.Consumes = []string{earlier[src.Intn(len(earlier))]}
				}
			}
			if src.Chance(20) {
				spec.Risk = []model.RiskTag{model.RiskConcurrency}
			}
			siblings = append(siblings, spec)
			sc.Leaves = append(sc.Leaves, spec)
		}
	}
	return sc
}

// freeFiles lists the Pool files no sibling and none of taken holds, in Pool order.
// Siblings leave at least one free: a parent has at most 2 leaves of at most 2 files.
func freeFiles(siblings []TaskSpec, taken []string) []string {
	var free []string
	for _, f := range Pool {
		if slices.Contains(taken, f) {
			continue
		}
		held := false
		for _, s := range siblings {
			held = held || slices.Contains(s.Files, f)
		}
		if !held {
			free = append(free, f)
		}
	}
	return free
}

func quoteList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = strconv.Quote(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// PlanText renders the scenario as plan markdown.
func (s Scenario) PlanText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Fuzz plan\n\n**Goal:** fuzz\n**Spec:** `spec.md`\n\n```spindle-run\ntype = %q\nslug = %q\n```\n\n", s.Type, s.Slug)
	lastParent := ""
	for _, l := range s.Leaves {
		if p := parentOf(l.ID); p != lastParent {
			lastParent = p
			fmt.Fprintf(&b, "## Task %s: P%s\n\n- [ ] do it\n\n```spindle-task\nid = %q\n```\n\n", p, p, p)
		}
		fmt.Fprintf(&b, "### Task %s: T%s\n\n- [ ] do it\n\n```spindle-task\nid = %q\n", l.ID, l.ID, string(l.ID))
		if len(l.Files) > 0 {
			fmt.Fprintf(&b, "files = %s\n", quoteList(l.Files))
		}
		if len(l.Produces) > 0 {
			fmt.Fprintf(&b, "produces = %s\n", quoteList(l.Produces))
		}
		if len(l.Consumes) > 0 {
			fmt.Fprintf(&b, "consumes = %s\n", quoteList(l.Consumes))
		}
		risk := make([]string, len(l.Risk))
		for i, r := range l.Risk {
			risk[i] = string(r)
		}
		fmt.Fprintf(&b, "test = \"true\"\nrisk = %s\n```\n\n", quoteList(risk))
	}
	return b.String()
}

// Plan parses PlanText.
func (s Scenario) Plan() (*plan.Plan, error) {
	return plan.Parse("plan.md", []byte(s.PlanText()))
}

// FromPlan is the inverse of PlanText for plans of its shape.
func FromPlan(p *plan.Plan) Scenario {
	sc := Scenario{Type: p.Type, Slug: p.Slug}
	for _, id := range p.Leaves() {
		t := p.Tasks[id]
		sc.Leaves = append(sc.Leaves, TaskSpec{
			ID:       id,
			Files:    slices.Clone(t.Files),
			Produces: slices.Clone(t.Produces),
			Consumes: slices.Clone(t.Consumes),
			Risk:     slices.Clone(t.Risk),
		})
	}
	return sc
}

// clone returns a deep copy.
func (s Scenario) clone() Scenario {
	c := s
	c.Leaves = make([]TaskSpec, len(s.Leaves))
	for i, l := range s.Leaves {
		l.Files = slices.Clone(l.Files)
		l.Produces = slices.Clone(l.Produces)
		l.Consumes = slices.Clone(l.Consumes)
		l.Risk = slices.Clone(l.Risk)
		c.Leaves[i] = l
	}
	return c
}

func (s Scenario) index(id model.TaskID) int {
	return slices.IndexFunc(s.Leaves, func(l TaskSpec) bool { return l.ID == id })
}

// Drop removes a leaf, and with it any parent left empty, and strips the
// symbols the leaf produced from every Consumes. It returns false when the
// id is unknown or no leaf would remain.
func (s Scenario) Drop(id model.TaskID) (Scenario, bool) {
	i := s.index(id)
	if i < 0 || len(s.Leaves) < 2 {
		return s, false
	}
	c := s.clone()
	gone := c.Leaves[i].Produces
	c.Leaves = slices.Delete(c.Leaves, i, i+1)
	for j := range c.Leaves {
		c.Leaves[j].Consumes = slices.DeleteFunc(c.Leaves[j].Consumes, func(sym string) bool {
			return slices.Contains(gone, sym)
		})
	}
	return c, true
}

// Narrow removes the last file of a leaf that has 2 or more files.
func (s Scenario) Narrow(id model.TaskID) (Scenario, bool) {
	i := s.index(id)
	if i < 0 || len(s.Leaves[i].Files) < 2 {
		return s, false
	}
	c := s.clone()
	c.Leaves[i].Files = c.Leaves[i].Files[:len(c.Leaves[i].Files)-1]
	return c, true
}

// Declare appends the files the leaf lacks. It returns false when another
// leaf holds one of them, the leaf would exceed 3 files, or nothing is added.
func (s Scenario) Declare(id model.TaskID, files []string) (Scenario, bool) {
	i := s.index(id)
	if i < 0 {
		return s, false
	}
	c := s.clone()
	leaf := &c.Leaves[i]
	added := false
	for _, f := range files {
		// Any file another leaf holds rejects the whole call.
		for j, o := range c.Leaves {
			if j != i && slices.Contains(o.Files, f) {
				return s, false
			}
		}
		if !slices.Contains(leaf.Files, f) {
			leaf.Files = append(leaf.Files, f)
			added = true
		}
	}
	if !added || len(leaf.Files) > maxDeclared {
		return s, false
	}
	return c, true
}
