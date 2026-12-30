package plan

import (
	"regexp"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/markdown"
	"github.com/stanlrt/spindle/internal/model"
)

// ChangeKind classifies the difference between two versions of a plan.
type ChangeKind string

const (
	// ChangeNone: the plans mean the same.
	ChangeNone ChangeKind = "none"
	// ChangeBookkeeping: only produces, consumes or shared-symbols rows differ.
	ChangeBookkeeping ChangeKind = "bookkeeping"
	// ChangeFilesAdded: the only difference is new entries in tasks' files.
	ChangeFilesAdded ChangeKind = "files-added"
	// ChangeProse: only task body text differs, outside spindle-task blocks
	// and heading lines. The preamble is never prose.
	ChangeProse ChangeKind = "prose"
	// ChangeStructural: any other difference.
	ChangeStructural ChangeKind = "structural"
)

// Change is the result of Classify.
type Change struct {
	Kind ChangeKind
	// Added lists, per task, the files the new plan adds (ChangeFilesAdded).
	Added map[model.TaskID][]string
	// Tasks lists, sorted, the task ids whose block or section text differs,
	// plus added and removed ids (ChangeStructural).
	Tasks []model.TaskID
}

// headingRE matches a Markdown ATX heading line: up to three spaces, one to
// six #, then a space or the line end.
var headingRE = regexp.MustCompile(`^ {0,3}#{1,6}([ \t]|$)`)

var checkedBoxRE = regexp.MustCompile(`(?m)^(\s*[-*+] )\[[xX]\]`)

// UncheckBoxes turns every checked list box into an unchecked one. The plan
// hash and Classify both use it, so a tick is never a plan change.
func UncheckBoxes(s string) string { return checkedBoxRE.ReplaceAllString(s, "${1}[ ]") }

// Classify compares an adopted plan with a live plan. A nil plan counts as an
// empty one. Prose with bookkeeping is bookkeeping; prose with files-added is
// files-added.
func Classify(old, next *Plan) Change {
	if old == nil {
		old = &Plan{}
	}
	if next == nil {
		next = &Plan{}
	}
	oldProse, oldRows := splitPreamble(old.Preamble)
	newProse, newRows := splitPreamble(next.Preamble)
	structural := oldProse != newProse
	bookkeeping := !slices.Equal(oldRows, newRows)
	prose := false
	added := map[model.TaskID][]string{}
	differ := map[model.TaskID]bool{}

	for id := range old.Tasks {
		if next.Tasks[id] == nil {
			structural = true
			differ[id] = true
		}
	}
	for id, nt := range next.Tasks {
		ot := old.Tasks[id]
		if ot == nil {
			structural = true
			differ[id] = true
			continue
		}
		oldHeads, oldBody := taskProse(ot)
		newHeads, newBody := taskProse(nt)
		if oldBody != newBody {
			prose = true
			differ[id] = true
		}
		if oldHeads != newHeads || ot.Title != nt.Title || ot.Parent != nt.Parent ||
			ot.Test != nt.Test || ot.IntegrationTest != nt.IntegrationTest ||
			ot.RiskDeclared != nt.RiskDeclared ||
			!sameSet(ot.OpenQuestions, nt.OpenQuestions) || !sameSet(ot.Risk, nt.Risk) {
			structural = true
			differ[id] = true
		}
		if !sameSet(ot.Produces, nt.Produces) || !sameSet(ot.Consumes, nt.Consumes) {
			bookkeeping = true
			differ[id] = true
		}
		if !sameSet(ot.Files, nt.Files) {
			differ[id] = true
			for _, f := range nt.Files {
				if !slices.Contains(ot.Files, f) {
					added[id] = append(added[id], f)
				}
			}
			for _, f := range ot.Files {
				if !slices.Contains(nt.Files, f) {
					structural = true
				}
			}
		}
	}
	if !structural && !slices.Equal(old.Order, next.Order) {
		structural = true
		for i, id := range next.Order {
			if old.Order[i] != id {
				differ[id] = true
			}
		}
	}

	switch {
	case structural, bookkeeping && len(added) > 0:
		tasks := make([]model.TaskID, 0, len(differ))
		for id := range differ {
			tasks = append(tasks, id)
		}
		slices.Sort(tasks)
		return Change{Kind: ChangeStructural, Tasks: tasks}
	case len(added) > 0:
		return Change{Kind: ChangeFilesAdded, Added: added}
	case bookkeeping:
		return Change{Kind: ChangeBookkeeping}
	case prose:
		return Change{Kind: ChangeProse}
	default:
		return Change{Kind: ChangeNone}
	}
}

// sameSet reports whether a and b hold the same values, ignoring order.
func sameSet[T ~string](a, b []T) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

// normalizeSpace unchecks checked boxes and collapses all whitespace.
func normalizeSpace(s string) string {
	s = UncheckBoxes(s)
	return strings.Join(strings.Fields(s), " ")
}

// taskProse splits a task's section text without its spindle-task block
// into its heading lines and its body text, both normalized. A heading line
// is a Markdown heading (headingRE) outside fenced blocks.
func taskProse(t *Task) (string, string) {
	lines := strings.Split(t.Section, "\n")
	start := t.BlockLine - t.HeadingLine
	if start >= 0 && start < len(lines) {
		marker, _ := markdown.FenceOpen(strings.TrimLeft(lines[start], " "))
		end := len(lines)
		for i := start + 1; i < len(lines); i++ {
			trimmed := strings.TrimLeft(strings.TrimSuffix(lines[i], "\r"), " ")
			if marker != "" && markdown.FenceCloses(trimmed, marker) {
				end = i + 1
				break
			}
		}
		lines = slices.Concat(lines[:start], lines[end:])
	}
	var heads, body []string
	var marker string
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		switch {
		case marker != "":
			if markdown.FenceCloses(trimmed, marker) {
				marker = ""
			}
		case headingRE.MatchString(strings.TrimSuffix(line, "\r")):
			heads = append(heads, line)
			continue
		default:
			marker, _ = markdown.FenceOpen(trimmed)
		}
		body = append(body, line)
	}
	return normalizeSpace(strings.Join(heads, "\n")), normalizeSpace(strings.Join(body, "\n"))
}

// splitPreamble returns the normalized preamble prose without the shared
// symbols table and its heading, and the table's rows with the spacing around
// each cell removed, sorted. The table is the run of "|" lines whose header
// row starts with the cell "Symbol", with or without a heading. Fenced blocks
// are prose.
func splitPreamble(pre string) (string, []string) {
	var prose, rows []string
	var marker string
	inTable := false
	for _, line := range strings.Split(pre, "\n") {
		trimmed := strings.TrimSpace(line)
		if marker != "" {
			if markdown.FenceCloses(strings.TrimLeft(line, " "), marker) {
				marker = ""
			}
			prose = append(prose, line)
			continue
		}
		if m, _ := markdown.FenceOpen(strings.TrimLeft(line, " ")); m != "" {
			marker = m
			inTable = false
			prose = append(prose, line)
			continue
		}
		switch {
		case isSymbolHeader(trimmed) || (inTable && strings.HasPrefix(trimmed, "|")):
			inTable = true
			rows = append(rows, tableRow(trimmed))
		case strings.HasPrefix(trimmed, "#") &&
			strings.Contains(strings.ToLower(trimmed), "shared symbols"):
			inTable = false // the table's own heading moves with it
		default:
			inTable = false
			prose = append(prose, line)
		}
	}
	slices.Sort(rows)
	return normalizeSpace(strings.Join(prose, "\n")), rows
}

// isSymbolHeader reports whether line is a table header row whose first cell
// is "Symbol".
func isSymbolHeader(line string) bool {
	if !strings.HasPrefix(line, "|") {
		return false
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(line, "|"), "|")
	return strings.EqualFold(strings.TrimSpace(first), "symbol")
}

// tableRow removes the spacing around each cell of a table row.
func tableRow(line string) string {
	cells := strings.Split(line, "|")
	for i, c := range cells {
		cells[i] = strings.Join(strings.Fields(c), " ")
	}
	return strings.Join(cells, "|")
}
