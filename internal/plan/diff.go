package plan

import (
	"regexp"
	"slices"
	"strings"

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

var checkedBoxRE = regexp.MustCompile(`(?m)^(\s*[-*+] )\[[xX]\]`)

// UncheckBoxes turns every checked list box into an unchecked one. The plan
// hash and Classify both use it, so a tick is never a plan change.
func UncheckBoxes(s string) string { return checkedBoxRE.ReplaceAllString(s, "${1}[ ]") }

// Classify compares an adopted plan with a live plan. A nil plan counts as an
// empty one.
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
		if taskProse(ot) != taskProse(nt) || ot.Title != nt.Title || ot.Parent != nt.Parent ||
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

// taskProse is a task's section text without its spindle-task block.
func taskProse(t *Task) string {
	lines := strings.Split(t.Section, "\n")
	start := t.BlockLine - t.HeadingLine
	if start < 0 || start >= len(lines) {
		return normalizeSpace(t.Section)
	}
	marker, _ := fenceOpen(strings.TrimLeft(lines[start], " "))
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		trimmed := strings.TrimLeft(strings.TrimSuffix(lines[i], "\r"), " ")
		if marker != "" && isClosing(trimmed, marker) {
			end = i + 1
			break
		}
	}
	return normalizeSpace(strings.Join(slices.Concat(lines[:start], lines[end:]), "\n"))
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
			if isClosing(strings.TrimLeft(line, " "), marker) {
				marker = ""
			}
			prose = append(prose, line)
			continue
		}
		if m, _ := fenceOpen(strings.TrimLeft(line, " ")); m != "" {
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
