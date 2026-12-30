package trunk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/task"
)

// ConflictError means that a commit cannot be joined with trunk.
type ConflictError struct{ Files []string }

func (e *ConflictError) Error() string {
	if len(e.Files) == 0 {
		return "the branch conflicts with trunk"
	}
	return fmt.Sprintf("the branch conflicts with trunk in %q", e.Files)
}

// ErrNotOpen means that a task has no folder on trunk. It may be closed
// already, as after a crash that followed the push of its closing edit.
var ErrNotOpen = errors.New("the task has no folder on trunk")

// Close is the closing edit of an open task: its folder goes, and its closing
// file comes. The caller adds the message. The error is ErrNotOpen when there
// is nothing to close.
func (s State) Close(id string, outcome task.Outcome, date time.Time) (Change, error) {
	var folder *task.Folder
	for i := range s.Folders {
		if s.Folders[i].ID() == id {
			folder = &s.Folders[i]
		}
	}
	if folder == nil {
		return Change{}, fmt.Errorf("%w: %s", ErrNotOpen, id)
	}
	for _, c := range s.Closed {
		if c.ID == id {
			return Change{}, fmt.Errorf("task %q already has %s; an id is never reused, so rename its folder", id, c.Path())
		}
	}
	// A damaged task must still be possible to cancel. So its title may be
	// missing or have tabs and line breaks, and task.toml may be missing.
	t, _ := task.Parse(*folder)
	blobs := s.Blobs[id]
	if blobs.Task == "" && outcome != task.Cancelled {
		return Change{}, fmt.Errorf("task %q has no task.toml on trunk, so it can only be cancelled", id)
	}
	line := task.Closing{
		Date: date, ID: id, Outcome: outcome,
		TaskBlob: cmp.Or(blobs.Task, task.NoBlob),
		SpecBlob: cmp.Or(blobs.Spec, task.NoBlob),
		Title:    cmp.Or(strings.Join(strings.Fields(t.Title), " "), id),
	}
	text, err := line.Line()
	if err != nil {
		return Change{}, err
	}
	file := task.ClosedFile{ID: id}
	return Change{Remove: []string{folder.Dir}, Put: []File{{Path: file.Path(), Data: []byte(text)}}}, nil
}

// CloseMissing writes a cancelled closing line without blobs for a task whose
// folder is already gone from trunk without a closing line.
func (s State) CloseMissing(id string, date time.Time) (Change, error) {
	for i := range s.Folders {
		if s.Folders[i].ID() == id {
			return s.Close(id, task.Cancelled, date)
		}
	}
	for _, c := range s.Closed {
		if c.ID == id {
			return Change{}, fmt.Errorf("task %q already has %s; an id is never reused, so rename its folder", id, c.Path())
		}
	}
	line := task.Closing{
		Date: date, ID: id, Outcome: task.Cancelled,
		TaskBlob: task.NoBlob, SpecBlob: task.NoBlob, Title: id,
	}
	text, err := line.Line()
	if err != nil {
		return Change{}, err
	}
	file := task.ClosedFile{ID: id}
	return Change{Put: []File{{Path: file.Path(), Data: []byte(text)}}}, nil
}

// ClosingMessage returns the message of the commit that closed the task on the
// given version of trunk, or "" when nothing closed it. It finds the candidate
// also behind the commit with which a person merged it, and ignores a later
// commit that packs and deletes the single-task closing file.
func (t *Trunk) ClosingMessage(ctx context.Context, trunk, id string) (string, error) {
	file := task.ClosedFile{ID: id}
	return t.repo.Git(ctx, "log", "-1", "--diff-filter=AM", "--no-show-signature", "--format=%B", trunk, "--", file.Path())
}

// Claim is the finished work of a builder.
type Claim struct {
	ID     string
	Commit string // the last commit of the builder's branch
	Date   time.Time
	// Message is the message of the candidate.
	Message string
}

// Candidate joins the claimed commit with trunk, as read into s, and closes the
// task. The result is one commit on top of trunk. It is on no branch yet. The
// error is that of Merge.Err when the two do not fit together, and a
// *DisplacedError when the closing edit does not fit into the result.
func (t *Trunk) Candidate(ctx context.Context, s State, c Claim) (string, error) {
	change, err := s.Close(c.ID, task.Done, c.Date)
	if err != nil {
		return "", err
	}
	change.Message = c.Message
	merges, err := t.Merges(ctx, s.Commit, []string{c.Commit})
	if err != nil {
		return "", err
	}
	if err := merges[0].Err(); err != nil {
		return "", err
	}
	return t.commitOn(ctx, s.Commit, merges[0].Tree, change)
}
