package task

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/tomlread"
)

// Outcome says how a task was closed.
type Outcome string

// The outcomes of a closed task.
const (
	Done      Outcome = "done"
	Cancelled Outcome = "cancelled"
)

// laterOutcomes are written by a newer spindle. This version cannot act on
// them, but a line with one of them is not damaged.
var laterOutcomes = []Outcome{"approved", "reopened"}

// The ways out of a closing line that cannot be read.
const (
	fixDamage  = "spindle writes this file; restore it from the history of git"
	fixVersion = "update spindle"
)

// NoBlob stands for a file that the closed task did not have: spec.md for a stub,
// and task.toml for a damaged task, which can only be cancelled.
const NoBlob = "-"

const dateLayout = "2006-01-02"

// Closing is one closing line.
type Closing struct {
	Date    time.Time // only the day counts
	ID      string
	Outcome Outcome
	// TaskBlob and SpecBlob are the git blobs of the deleted files, or NoBlob.
	TaskBlob, SpecBlob string
	Title              string
}

// ClosedFile is docs/spindle/closed/<ID>.tsv.
type ClosedFile struct {
	ID   string
	Data []byte
}

// Path is the place of the file in the repository.
func (f ClosedFile) Path() string { return "docs/spindle/closed/" + f.ID + ".tsv" }

// Line renders c with its final newline. It fails when Closings could not
// read the line back.
func (c Closing) Line() (string, error) {
	line := strings.Join([]string{c.Date.Format(dateLayout), c.ID, string(c.Outcome), c.TaskBlob, c.SpecBlob, c.Title}, "\t") + "\n"
	if _, err := (ClosedFile{ID: c.ID, Data: []byte(line)}).Closings(); err != nil {
		return "", err
	}
	return line, nil
}

// Closings reads the lines of the file, oldest first. The last one decides.
// The error is a Problem.
func (f ClosedFile) Closings() ([]Closing, error) {
	lines, problem := f.read()
	if problem != nil {
		return nil, *problem
	}
	return lines, nil
}

func (f ClosedFile) read() ([]Closing, *Problem) {
	var out []Closing
	for line := range strings.Lines(string(f.Data)) {
		c, key, rule := f.parse(strings.TrimSuffix(line, "\n"))
		if rule != "" {
			p := &Problem{File: f.Path(), Line: len(out) + 1, Key: key, Rule: rule, Fix: fixDamage}
			if slices.Contains(laterOutcomes, c.Outcome) {
				p.Fix = fixVersion
			}
			return nil, p
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, &Problem{File: f.Path(), Key: "line", Rule: "is missing", Fix: fixDamage}
	}
	return out, nil
}

var blobPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// parse reads one line. A non-empty rule says what is wrong with key.
func (f ClosedFile) parse(line string) (c Closing, key, rule string) {
	col := strings.Split(line, "\t")
	if len(col) != 6 {
		return c, "line", fmt.Sprintf("has %d columns, not 6", len(col))
	}
	date, err := time.Parse(dateLayout, col[0])
	c = Closing{Date: date, ID: col[1], Outcome: Outcome(col[2]), TaskBlob: col[3], SpecBlob: col[4], Title: col[5]}
	switch {
	case slices.Contains(laterOutcomes, c.Outcome):
		return c, "outcome", fmt.Sprintf("%q comes from a newer spindle", c.Outcome)
	case err != nil:
		return c, "date", fmt.Sprintf("%q is not a date like 2027-01-08", col[0])
	case c.ID != f.ID:
		return c, "id", fmt.Sprintf("%q does not match the file name", c.ID)
	case c.Outcome != Done && c.Outcome != Cancelled:
		return c, "outcome", fmt.Sprintf("%q is neither %s nor %s", c.Outcome, Done, Cancelled)
	case !blobPattern.MatchString(c.TaskBlob) && (c.TaskBlob != NoBlob || c.Outcome != Cancelled):
		return c, "task.toml blob", fmt.Sprintf("%q is not a git object id", c.TaskBlob)
	case c.SpecBlob != NoBlob && !blobPattern.MatchString(c.SpecBlob):
		return c, "spec.md blob", fmt.Sprintf("%q is not a git object id", c.SpecBlob)
	case tomlread.Blank(c.Title):
		return c, "title", "is missing"
	}
	return c, "", ""
}
