package plan

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/stanlrt/spindle/internal/model"
)

// vague is the legacy plan-batches VAGUE set. Words here are themes, not symbols.
var vague = map[string]bool{
	"related": true, "relates": true, "similar": true, "same": true,
	"theme": true, "thematic": true, "see": true, "also": true,
	"connected": true, "part": true, "linked": true, "associated": true,
	"context": true, "together": true, "adjacent": true, "nearby": true,
	"samearea": true, "samefeature": true, "n/a": true, "na": true,
	"none": true, "tbd": true, "todo": true, "unknown": true,
	"misc": true, "general": true,
}

// VagueSymbol reports whether s names no real symbol: after removing '-' and
// '_', every word is a theme word or shorter than two characters.
func VagueSymbol(s string) bool {
	s = strings.NewReplacer("-", "", "_", "").Replace(s)
	for _, w := range strings.Fields(s) {
		if !vague[strings.ToLower(w)] && utf8.RuneCountInString(w) >= 2 {
			return false
		}
	}
	return true
}

// TypeMsg is the message for a change type outside the allowed [commit] types.
func TypeMsg(typ string, allowed []string) string {
	return fmt.Sprintf("type %q is not in [commit] types (allowed: %s)", typ, strings.Join(allowed, ", "))
}

// Validate checks the whole tree against l and returns every problem found.
func (p *Plan) Validate(l Limits) []error {
	var errs []error
	add := func(tasks []model.TaskID, format string, args ...any) {
		errs = append(errs, &Problem{Tasks: tasks, Msg: fmt.Sprintf(format, args...)})
	}

	if l.Vocab != nil && !slices.Contains(l.Vocab.Types, string(p.Type)) {
		add(nil, "spindle-run: %s", TypeMsg(string(p.Type), l.Vocab.Types))
	}

	for _, id := range p.Order {
		t := p.Tasks[id]
		if t.Depth > l.MaxDepth {
			add([]model.TaskID{id}, "task %s: depth %d exceeds limit %d", id, t.Depth, l.MaxDepth)
		}
		if len(t.Children) > l.MaxChildren {
			add([]model.TaskID{id}, "task %s: %d children exceed limit %d", id, len(t.Children), l.MaxChildren)
		}
		if len(t.Children) > 0 && declaresLeafFields(t) {
			add([]model.TaskID{id}, "task %s: parent declares files, produces, consumes or test; only leaves declare them", id)
		}
		if len(t.Children) == 0 && t.IntegrationTest != "" {
			add([]model.TaskID{id}, "task %s: leaf declares integration_test; only parents do", id)
		}
		if len(t.Children) > 0 && len(t.Risk) > 0 {
			add([]model.TaskID{id}, "task %s: parent declares risk", id)
		}
	}

	leaves := p.Leaves()
	if len(leaves) > l.MaxLeaves {
		add(nil, "plan has %d leaves, limit %d", len(leaves), l.MaxLeaves)
	}

	var symOrder []string
	producers := map[string][]model.TaskID{}
	for _, id := range leaves {
		for _, sym := range uniq(p.Tasks[id].Produces) {
			if _, seen := producers[sym]; !seen {
				symOrder = append(symOrder, sym)
			}
			producers[sym] = append(producers[sym], id)
		}
	}
	for _, sym := range symOrder {
		if ids := producers[sym]; len(ids) > 1 {
			add(ids, "symbol %s produced by more than one leaf: %s", sym, joinIDs(ids))
		}
	}

	// A finished sibling owns no file here: only two unfinished siblings
	// that declare the same file are refused.
	owners := map[string]model.TaskID{}
	for _, id := range p.Order {
		t := p.Tasks[id]
		if l.finished(id) {
			continue
		}
		for _, f := range t.Files {
			key := string(t.Parent) + "\x00" + path.Clean(f)
			prev, ok := owners[key]
			if ok && prev != id {
				add([]model.TaskID{prev, id}, "siblings %s and %s both declare file %s", prev, id, f)
				continue
			}
			owners[key] = id
		}
	}

	for _, id := range p.Order {
		t := p.Tasks[id]
		for _, sym := range t.Produces {
			if VagueSymbol(sym) {
				add([]model.TaskID{id}, "task %s: produces %q is a theme, not a symbol", id, sym)
			}
		}
		for _, sym := range t.Consumes {
			if VagueSymbol(sym) {
				add([]model.TaskID{id}, "task %s: consumes %q is a theme, not a symbol", id, sym)
			}
		}
	}

	adj := p.Deps()
	reportCycles(leaves, adj, add)
	return errs
}

func reportCycles(leaves []model.TaskID, adj map[model.TaskID][]model.TaskID, add func([]model.TaskID, string, ...any)) {
	const (
		unvisited = iota
		onStack
		done
	)
	state := map[model.TaskID]int{}
	var stack []model.TaskID
	var visit func(id model.TaskID)
	visit = func(id model.TaskID) {
		state[id] = onStack
		stack = append(stack, id)
		for _, next := range adj[id] {
			switch state[next] {
			case unvisited:
				visit(next)
			case onStack:
				start := 0
				for i, s := range stack {
					if s == next {
						start = i
						break
					}
				}
				cycle := append(append([]model.TaskID(nil), stack[start:]...), next)
				parts := make([]string, len(cycle))
				for i, c := range cycle {
					parts[i] = string(c)
				}
				add(dedupeIDs(cycle), "dependency cycle: %s", strings.Join(parts, " -> "))
			}
		}
		stack = stack[:len(stack)-1]
		state[id] = done
	}
	for _, id := range leaves {
		if state[id] == unvisited {
			visit(id)
		}
	}
}

func declaresLeafFields(t *Task) bool {
	return len(t.Files) > 0 || len(t.Produces) > 0 || len(t.Consumes) > 0 || t.Test != ""
}

func uniq(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// dedupeIDs returns ids without repeats, keeping first occurrences in order.
func dedupeIDs(ids []model.TaskID) []model.TaskID {
	var out []model.TaskID
	for _, id := range ids {
		if !containsID(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func containsID(ids []model.TaskID, id model.TaskID) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

func joinIDs(ids []model.TaskID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = string(id)
	}
	return strings.Join(parts, ", ")
}

// Deps maps each leaf to the leaves producing a symbol it consumes, each list
// in plan order without duplicates. A consumed symbol no leaf produces is
// external and adds no edge. Leaves without producers have no entry.
func (p *Plan) Deps() map[model.TaskID][]model.TaskID {
	leaves := p.Leaves()
	deps := make(map[model.TaskID][]model.TaskID, len(leaves))
	for _, id := range leaves {
		consumed := p.Tasks[id].Consumes
		for _, prod := range leaves {
			if slices.ContainsFunc(p.Tasks[prod].Produces, func(sym string) bool { return slices.Contains(consumed, sym) }) {
				deps[id] = append(deps[id], prod)
			}
		}
	}
	return deps
}
