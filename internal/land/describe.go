package land

import (
	"fmt"
	"regexp"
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
