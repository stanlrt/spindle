package land

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/task"
)

// Describe writes the text of a candidate from the report of the builder. It
// serves as the message of the commit, below the title, and as the text of the
// pull request.
func Describe(t task.Task, builderCommit string, r task.Report) string {
	proof := map[string]string{}
	for _, e := range r.Evidence {
		proof[e.Rule] = strings.TrimSpace(e.Proof)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Task: %s\nBuilt from: %s\n\n%s\n\n## Conditions\n\n", t.ID, builderCommit, strings.TrimSpace(r.Summary))
	for _, a := range t.Accept {
		fmt.Fprintf(&b, "- %s\n  - %s\n  - Evidence of the builder: %s\n", strings.TrimSpace(a.Rule), judge(a), indent(proof[a.Rule]))
	}
	fmt.Fprintf(&b, "\n"+interfaceTitle+"%s\n\n"+notDoneTitle+"%s\n", strings.TrimSpace(r.Interface), strings.TrimSpace(r.NotDone))
	if len(r.Answers) > 0 {
		b.WriteString("\n## Finding answers\n\n")
		for _, a := range r.Answers {
			fmt.Fprintf(&b, "- %s (%s): %s — %s\n", strings.TrimSpace(a.Rule), strings.TrimSpace(a.Place), a.Resolution, indent(strings.TrimSpace(a.Reason)))
		}
	}
	return b.String()
}

const (
	interfaceTitle = "## Interface\n\n"
	notDoneTitle   = "## Not done\n\n"
)

// Landed is what the message of a landed candidate tells the work that follows.
type Landed struct {
	// BuiltFrom is the commit of the builder that the candidate was made from.
	BuiltFrom string
	// Interface is that of the report.
	Interface string
}

var (
	builtFrom = regexp.MustCompile(`(?m)^Built from: ([0-9a-f]{40}|[0-9a-f]{64})$`)
	taskLine  = regexp.MustCompile(`(?m)^Task: (\S+)$`)
)

// ReadBack reads the section of id from a text of Describe. When the message
// holds several tasks (as in a batched landing), only id's section is read.
// A person may have edited a single-task message at the merge; BuiltFrom is
// empty then, or Interface is the whole text.
func ReadBack(id, message string) Landed {
	message = strings.ReplaceAll(message, "\r\n", "\n")
	section, found := taskSection(id, message)
	if !found {
		return Landed{}
	}
	l := Landed{Interface: strings.TrimSpace(section)}
	if m := builtFrom.FindStringSubmatch(section); m != nil {
		l.BuiltFrom = m[1]
	}
	if end := strings.LastIndex(section, "\n"+notDoneTitle); end >= 0 {
		if start := strings.LastIndex(section[:end], "\n"+interfaceTitle); start >= 0 {
			l.Interface = strings.TrimSpace(section[start+len("\n"+interfaceTitle) : end])
		}
	}
	return l
}

// taskSection extracts the slice of message that belongs to id. If the message
// has no Task: headers at all (e.g. a human rewrote a single-task merge
// message), it returns the whole message. If Task: headers are present and id
// is not among them, found is false.
func taskSection(id, message string) (section string, found bool) {
	matches := taskLine.FindAllStringSubmatchIndex(message, -1)
	if len(matches) == 0 || id == "" {
		return message, true
	}
	for i, m := range matches {
		if message[m[2]:m[3]] == id {
			end := len(message)
			if i+1 < len(matches) {
				end = matches[i+1][0]
			}
			return message[m[0]:end], true
		}
	}
	return "", false
}

// DescribeGroup formats the title and body for a grouped pull request (and
// combined commit message) summarizing 1..N tasks sharing group. Tasks are
// ordered by ID for deterministic output.
func DescribeGroup(group string, tasks []Candidate) (title, body string) {
	sorted := slices.Clone(tasks)
	slices.SortFunc(sorted, func(a, b Candidate) int { return cmp.Compare(a.ID, b.ID) })

	titles := make([]string, 0, len(sorted))
	for _, c := range sorted {
		t := strings.TrimSpace(c.Title)
		if t == "" {
			t = c.ID
		}
		titles = append(titles, t)
	}
	title = fmt.Sprintf("[%s] %s", group, strings.Join(titles, "; "))

	var b strings.Builder
	noun := "tasks"
	if len(sorted) == 1 {
		noun = "task"
	}
	fmt.Fprintf(&b, "Group: `%s` (%d %s)\n\n### Included tasks\n\n", group, len(sorted), noun)
	for i, c := range sorted {
		fmt.Fprintf(&b, "- `%s`: %s\n", c.ID, titles[i])
	}
	for i, c := range sorted {
		fmt.Fprintf(&b, "\n---\n\n### `%s` — %s\n\n", c.ID, titles[i])
		tb := strings.TrimSpace(c.Body)
		if !hasTaskHeader(c.ID, tb) {
			fmt.Fprintf(&b, "Task: %s\n\n", c.ID)
		}
		if tb != "" {
			b.WriteString(tb)
			b.WriteByte('\n')
		}
	}
	return title, b.String()
}

func hasTaskHeader(id, body string) bool {
	for _, m := range taskLine.FindAllStringSubmatch(body, -1) {
		if m[1] == id {
			return true
		}
	}
	return false
}

// taskIDsInBody extracts the sorted unique task IDs named by "Task: <id>" lines.
// When Spindle markers are present, only lines inside the last marker block are
// scanned so human comments outside the markers are ignored.
func taskIDsInBody(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if all := beginning.FindAllStringSubmatchIndex(body, -1); len(all) > 0 {
		at := all[len(all)-1]
		if inside, _, ok := strings.Cut(body[at[1]:], endMark); ok {
			body = inside
		}
	}
	matches := taskLine.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		if m[1] != "" {
			ids = append(ids, m[1])
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// judge says who decides on a condition. Nothing runs a check or a gate yet,
// so the text must not sound like a result.
func judge(a task.Accept) string {
	switch {
	case a.Check != "":
		return "Check, not run by spindle: `" + a.Check + "`"
	case a.Gate != "":
		return "Gate, not run by spindle: `" + a.Gate + "`"
	}
	return "Question for the reviewer: " + indent(strings.TrimSpace(a.Question))
}

// indent keeps later lines inside their list item.
func indent(s string) string { return strings.ReplaceAll(s, "\n", "\n    ") }
