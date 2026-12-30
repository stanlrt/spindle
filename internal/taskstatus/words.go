package taskstatus

import (
	"fmt"

	"github.com/stanlrt/spindle/internal/task"
)

// String says in one line what happened.
func (e Event) String() string {
	what, text := eventWords(e.Event), clean(e.Text)
	switch {
	case what == "":
		return text
	case text == "":
		return what
	}
	return what + ": " + text
}

// Closed is the text of `spindle status <id>` for a task that is closed on
// trunk and has no record left. When problem is non-nil, the closing file
// exists on trunk but cannot be read by this version of spindle, and problem
// is shown quoted.
func Closed(width int, id string, c task.Closing, problem error) string {
	p := newPage(width)
	p.head(0, id, c.Title, "")
	p.gap()
	if problem != nil {
		p.field("state", "closed, but its closing file cannot be read")
		p.fieldQuote("problem", problem.Error())
		return p.String()
	}
	p.text(0, fmt.Sprintf("%s was closed as %s on %s", p.id(0, id), c.Outcome, c.Date.Format("2006-01-02")))
	return p.String()
}
