package land

import (
	"fmt"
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
	fmt.Fprintf(&b, "\n## Interface\n\n%s\n\n## Not done\n\n%s\n", strings.TrimSpace(r.Interface), strings.TrimSpace(r.NotDone))
	return b.String()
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
