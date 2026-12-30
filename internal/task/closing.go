package task

import (
	"bytes"
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/stanlrt/spindle/internal/tomlread"
)

// PackedClosedPath is the repository path of packed closing lines.
const PackedClosedPath = "docs/spindle/closed.tsv"

// DefaultPackClosedThreshold is the number of individual closed/<id>.tsv
// files on trunk that triggers packing into docs/spindle/closed.tsv.
const DefaultPackClosedThreshold = 200

// Outcome says how a task was closed.
type Outcome string

// The outcomes of a closed task or condition.
const (
	Done      Outcome = "done"
	Cancelled Outcome = "cancelled"
	Approved  Outcome = "approved"
	Reopened  Outcome = "reopened"
)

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
	taskID, _, _ := SplitID(c.ID)
	if _, err := (ClosedFile{ID: taskID, Data: []byte(line)}).Closings(); err != nil {
		return "", err
	}
	return line, nil
}

// LastFor returns the last closing line whose ID equals target, if any.
func LastFor(lines []Closing, target string) (Closing, bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i].ID == target {
			return lines[i], true
		}
	}
	return Closing{}, false
}

// LastTaskOutcome returns the last task-level outcome (matching taskID without
// a "/<condition>" suffix), or "" if only condition lines exist.
func LastTaskOutcome(lines []Closing, taskID string) Outcome {
	if c, ok := LastFor(lines, taskID); ok {
		return c.Outcome
	}
	return ""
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
			if key == "outcome" {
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

// parse reads one line of a per-task closing file. A non-empty rule says what
// is wrong with key.
func (f ClosedFile) parse(line string) (c Closing, key, rule string) {
	return parseClosingLine(line, f.ID)
}

func parseClosingLine(line, expectedID string) (c Closing, key, rule string) {
	col := strings.Split(line, "\t")
	if len(col) != 6 {
		return c, "line", fmt.Sprintf("has %d columns, not 6", len(col))
	}
	date, err := time.Parse(dateLayout, col[0])
	c = Closing{Date: date, ID: col[1], Outcome: Outcome(col[2]), TaskBlob: col[3], SpecBlob: col[4], Title: col[5]}
	taskID, condName, isCond := SplitID(c.ID)
	switch {
	case err != nil:
		return c, "date", fmt.Sprintf("%q is not a date like 2027-01-08", col[0])
	case c.Outcome != Done && c.Outcome != Cancelled && c.Outcome != Approved && c.Outcome != Reopened:
		return c, "outcome", fmt.Sprintf("%q is not one of %s, %s, %s or %s", c.Outcome, Done, Cancelled, Approved, Reopened)
	case c.Outcome == Approved && (!isCond || taskID == "" || condName == "" || strings.Contains(condName, "/")):
		return c, "id", fmt.Sprintf("%q must name a condition as <task>/<name> for %s", c.ID, Approved)
	case (c.Outcome == Done || c.Outcome == Cancelled) && isCond:
		return c, "id", fmt.Sprintf("%q cannot name a condition for %s", c.ID, c.Outcome)
	case c.Outcome == Reopened && isCond && (taskID == "" || condName == "" || strings.Contains(condName, "/")):
		return c, "id", fmt.Sprintf("%q is not a valid condition id for %s", c.ID, Reopened)
	case expectedID != "" && taskID != expectedID:
		return c, "id", fmt.Sprintf("%q does not match the file name", c.ID)
	case expectedID == "" && (c.ID == "" || strings.ContainsFunc(c.ID, unicode.IsSpace)):
		return c, "id", fmt.Sprintf("%q is not a task id", c.ID)
	case !blobPattern.MatchString(c.TaskBlob) && (c.TaskBlob != NoBlob || c.Outcome != Cancelled):
		return c, "task.toml blob", fmt.Sprintf("%q is not a git object id", c.TaskBlob)
	case c.SpecBlob != NoBlob && !blobPattern.MatchString(c.SpecBlob):
		return c, "spec.md blob", fmt.Sprintf("%q is not a git object id", c.SpecBlob)
	case tomlread.Blank(c.Title):
		return c, "title", "is missing"
	}
	return c, "", ""
}

// ReadClosed merges older packed lines from docs/spindle/closed.tsv with newer
// per-task files from docs/spindle/closed/<id>.tsv. For any task id present in
// both, lines from closed/<id>.tsv always appear after packed lines so the
// per-task file is newer and decides the outcome.
//
// Any parse problems in packed are returned in problems while preserving raw
// lines for their task id so callers such as NewGraph refuse damaged entries.
func ReadClosed(packed []byte, files []ClosedFile) ([]ClosedFile, []Problem) {
	packedByID := map[string][]byte{}
	badPackedIDs := map[string]bool{}
	var problems []Problem
	if len(packed) > 0 {
		lineNo := 0
		for raw := range strings.Lines(string(packed)) {
			lineNo++
			line := strings.TrimSuffix(raw, "\n")
			c, key, rule := parseClosingLine(line, "")
			if rule != "" {
				p := Problem{File: PackedClosedPath, Line: lineNo, Key: key, Rule: rule, Fix: fixDamage}
				if key == "outcome" {
					p.Fix = fixVersion
				}
				problems = append(problems, p)
				if c.ID != "" {
					fileID, _, _ := SplitID(c.ID)
					badPackedIDs[fileID] = true
					packedByID[fileID] = append(packedByID[fileID], line+"\n"...)
				}
				continue
			}
			fileID, _, _ := SplitID(c.ID)
			packedByID[fileID] = append(packedByID[fileID], line+"\n"...)
		}
	}

	unpackedByID := map[string]ClosedFile{}
	for _, f := range files {
		unpackedByID[f.ID] = f
	}

	idSet := map[string]struct{}{}
	for id := range packedByID {
		idSet[id] = struct{}{}
	}
	for id := range unpackedByID {
		idSet[id] = struct{}{}
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	out := make([]ClosedFile, 0, len(ids))
	for _, id := range ids {
		pData, hasPacked := packedByID[id]
		uf, hasUnpacked := unpackedByID[id]
		switch {
		case hasPacked && hasUnpacked:
			if len(uf.Data) == 0 {
				// Preserve empty per-task file as damaged instead of hiding it
				// behind older packed lines.
				out = append(out, ClosedFile{ID: id})
				continue
			}
			if badPackedIDs[id] {
				// Do not copy damaged lines from closed.tsv into closed/<id>.tsv
				// so ClosedFile.Closings() never misattributes a closed.tsv
				// error to closed/<id>.tsv; the damaged line is already reported
				// in problems with PackedClosedPath and its exact line number.
				out = append(out, uf)
				continue
			}
			merged := make([]byte, 0, len(pData)+len(uf.Data))
			merged = append(merged, pData...)
			merged = append(merged, uf.Data...)
			out = append(out, ClosedFile{ID: id, Data: merged})
		case hasUnpacked:
			out = append(out, uf)
		default:
			out = append(out, ClosedFile{ID: id, Data: pData})
		}
	}
	return out, problems
}

// PackClosed appends valid per-task closing files deterministically (sorted by
// task ID) onto existingPacked so newer per-task lines always follow older
// packed lines. It refuses to append onto a corrupt existingPacked and refuses
// any invalid per-task closing file.
func PackClosed(existingPacked []byte, files []ClosedFile) ([]byte, []ClosedFile, error) {
	if len(existingPacked) > 0 {
		if _, probs := ReadClosed(existingPacked, nil); len(probs) > 0 {
			return nil, nil, probs[0]
		}
	}
	if len(files) == 0 {
		return slices.Clone(existingPacked), nil, nil
	}
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b ClosedFile) int { return cmp.Compare(a.ID, b.ID) })

	for _, f := range sorted {
		if _, err := f.Closings(); err != nil {
			return nil, nil, err
		}
	}

	var buf bytes.Buffer
	if len(existingPacked) > 0 {
		buf.Write(existingPacked)
		if existingPacked[len(existingPacked)-1] != '\n' {
			buf.WriteByte('\n')
		}
	}
	for _, f := range sorted {
		buf.Write(f.Data)
		if len(f.Data) > 0 && f.Data[len(f.Data)-1] != '\n' {
			buf.WriteByte('\n')
		}
	}
	return buf.Bytes(), sorted, nil
}
