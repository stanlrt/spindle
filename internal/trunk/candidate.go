package trunk

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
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

// unpackedClosedData returns the existing bytes of docs/spindle/closed/<id>.tsv
// on trunk, ensuring a trailing newline when non-empty.
func (s State) unpackedClosedData(id string) []byte {
	for _, f := range s.UnpackedClosed {
		if f.ID == id {
			if len(f.Data) == 0 {
				return nil
			}
			out := slices.Clone(f.Data)
			if out[len(out)-1] != '\n' {
				out = append(out, '\n')
			}
			return out
		}
	}
	return nil
}

// closedLines returns the parsed closing lines for id from s.Closed, if any.
func (s State) closedLines(id string) ([]task.Closing, bool, error) {
	for _, f := range s.Closed {
		if f.ID == id {
			lines, err := f.Closings()
			return lines, true, err
		}
	}
	return nil, false, nil
}

// Close is the closing edit of an open task: its folder goes, and its closing
// file comes (preserving any earlier condition approval or reopen lines). The
// caller adds the message. The error is ErrNotOpen when there is nothing to
// close.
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
	lines, hasClosed, cerr := s.closedLines(id)
	if hasClosed {
		if cerr != nil {
			return Change{}, fmt.Errorf("task %q already has %s; an id is never reused, so rename its folder", id, (task.ClosedFile{ID: id}).Path())
		}
		if taskOut := task.LastTaskOutcome(lines, id); taskOut == task.Done || taskOut == task.Cancelled {
			return Change{}, fmt.Errorf("task %q already has %s; an id is never reused, so rename its folder", id, (task.ClosedFile{ID: id}).Path())
		}
	}
	// A damaged task must still be possible to cancel. So its title may be
	// missing or have tabs and line breaks, and task.toml may be missing.
	t, _ := task.Parse(*folder)
	blobs := s.Blobs[id]
	if blobs.Task == "" && outcome != task.Cancelled {
		return Change{}, fmt.Errorf("task %q has no task.toml on trunk, so it can only be cancelled", id)
	}
	taskBlob := cmp.Or(blobs.Task, task.NoBlob)
	specBlob := cmp.Or(blobs.Spec, task.NoBlob)
	title := cmp.Or(strings.Join(strings.Fields(t.Title), " "), id)

	var buf strings.Builder
	buf.Write(s.unpackedClosedData(id))
	if outcome == task.Done {
		// Record approved closing lines for any human conditions not yet
		// recorded as approved on trunk (e.g. the last part or a non-part
		// human condition).
		for _, hc := range t.HumanConditions() {
			condID := id + "/" + hc.Human
			if c, ok := task.LastFor(lines, condID); ok && c.Outcome == task.Approved {
				continue
			}
			apLine := task.Closing{
				Date: date, ID: condID, Outcome: task.Approved,
				TaskBlob: taskBlob, SpecBlob: specBlob, Title: title,
			}
			text, err := apLine.Line()
			if err != nil {
				return Change{}, err
			}
			buf.WriteString(text)
		}
	}
	line := task.Closing{
		Date: date, ID: id, Outcome: outcome,
		TaskBlob: taskBlob, SpecBlob: specBlob, Title: title,
	}
	text, err := line.Line()
	if err != nil {
		return Change{}, err
	}
	buf.WriteString(text)
	file := task.ClosedFile{ID: id}
	return Change{Remove: []string{folder.Dir}, Put: []File{{Path: file.Path(), Data: []byte(buf.String())}}}, nil
}

// CloseMissing writes a cancelled closing line without blobs for a task whose
// folder is already gone from trunk without a closing line.
func (s State) CloseMissing(id string, date time.Time) (Change, error) {
	for i := range s.Folders {
		if s.Folders[i].ID() == id {
			return s.Close(id, task.Cancelled, date)
		}
	}
	lines, hasClosed, cerr := s.closedLines(id)
	if hasClosed {
		if cerr != nil {
			return Change{}, fmt.Errorf("task %q already has %s; an id is never reused, so rename its folder", id, (task.ClosedFile{ID: id}).Path())
		}
		if taskOut := task.LastTaskOutcome(lines, id); taskOut == task.Done || taskOut == task.Cancelled {
			return Change{}, fmt.Errorf("task %q already has %s; an id is never reused, so rename its folder", id, (task.ClosedFile{ID: id}).Path())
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
	data := append(s.unpackedClosedData(id), text...)
	file := task.ClosedFile{ID: id}
	return Change{Put: []File{{Path: file.Path(), Data: data}}}, nil
}

// ClosingMessage returns the message of the commit that closed the task (or
// approved the condition when id is "<task>/<cond>") on the given version of
// trunk, or "" when nothing closed it. It finds the candidate also behind the
// commit with which a person merged it, ignores a later commit that packs and
// deletes the single-task closing file, and avoids returning an unrelated
// reopen commit when looking up an approved condition or done task.
func (t *Trunk) ClosingMessage(ctx context.Context, trunk, id string) (string, error) {
	taskID, _, isCond := task.SplitID(id)
	file := task.ClosedFile{ID: taskID}
	if isCond {
		if msg, err := t.repo.Git(ctx, "log", "-1", "--diff-filter=AM", "-S", "\t"+id+"\t"+string(task.Approved)+"\t", "--no-show-signature", "--format=%B", trunk, "--", file.Path()); err != nil {
			return "", err
		} else if msg != "" {
			return msg, nil
		}
	}
	if msg, err := t.repo.Git(ctx, "log", "-1", "--diff-filter=AM", "-S", "\t"+taskID+"\t"+string(task.Done)+"\t", "--no-show-signature", "--format=%B", trunk, "--", file.Path()); err != nil {
		return "", err
	} else if msg != "" {
		return msg, nil
	}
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

var scratchGroupEnv = []string{
	"GIT_AUTHOR_NAME=spindle",
	"GIT_AUTHOR_EMAIL=spindle@localhost",
	"GIT_AUTHOR_DATE=1970-01-01T00:00:00Z",
	"GIT_COMMITTER_NAME=spindle",
	"GIT_COMMITTER_EMAIL=spindle@localhost",
	"GIT_COMMITTER_DATE=1970-01-01T00:00:00Z",
}

// CombineCandidates joins 1..N claimed commits with trunk (as read into s) and
// closes all included tasks in docs/spindle/closed/<id>.tsv, producing one
// commit on top of trunk without touching any checkout. The commit message is
// message (or claims[0].Message when message is empty). If any claim conflicts
// with trunk or with another claim in the batch, it returns *ConflictError.
func (t *Trunk) CombineCandidates(ctx context.Context, s State, claims []Claim, message string) (string, error) {
	if len(claims) == 0 {
		return "", errors.New("trunk: CombineCandidates requires at least one claim")
	}
	seen := make(map[string]bool, len(claims))
	combined := Change{Message: cmp.Or(message, claims[0].Message)}
	for _, c := range claims {
		if seen[c.ID] {
			return "", fmt.Errorf("trunk: duplicate task %q in CombineCandidates", c.ID)
		}
		seen[c.ID] = true
		ch, err := s.Close(c.ID, task.Done, c.Date)
		if err != nil {
			return "", err
		}
		combined.Remove = append(combined.Remove, ch.Remove...)
		combined.Put = append(combined.Put, ch.Put...)
	}

	accCommit := s.Commit
	var accTree string
	for i, c := range claims {
		merges, err := t.Merges(ctx, accCommit, []string{c.Commit})
		if err != nil {
			return "", err
		}
		if err := merges[0].Err(); err != nil {
			return "", err
		}
		accTree = merges[0].Tree
		if i+1 < len(claims) {
			out, err := t.repo.RunInput(ctx, scratchGroupEnv, []byte("spindle group intermediate\n"), "commit-tree", accTree, "-p", s.Commit, "-F", "-")
			if err != nil {
				return "", err
			}
			accCommit = strings.TrimSpace(string(out))
		}
	}
	return t.commitOn(ctx, s.Commit, accTree, combined)
}

// GroupCommitTasks returns the sorted task IDs whose closing files under
// docs/spindle/closed/<id>.tsv were added or modified by commit. When commit is
// not present in the local object store, it returns nil, nil.
func (t *Trunk) GroupCommitTasks(ctx context.Context, commit string) ([]string, error) {
	if strings.TrimSpace(commit) == "" || strings.HasPrefix(commit, "-") {
		return nil, nil
	}
	if _, err := t.repo.Git(ctx, "cat-file", "-e", commit+"^{commit}"); err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, nil
	}
	out, err := t.repo.Git(ctx, "diff-tree", "--no-commit-id", "--name-only", "-r", "--diff-filter=AM", commit, "--", closedDir)
	if err != nil {
		return nil, err
	}
	var ids []string
	prefix := closedDir + "/"
	for line := range strings.Lines(out) {
		p := strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok || strings.Contains(rest, "/") {
			continue
		}
		if id, ok := strings.CutSuffix(rest, ".tsv"); ok && id != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// PartCandidate builds a commit on top of trunk (as read into s) containing
// ONLY the file changes belonging to part (matching part.Files) from c.Commit
// plus the approved closing line for <id>/<part.Human> in
// docs/spindle/closed/<id>.tsv. The task folder remains open on trunk.
func (t *Trunk) PartCandidate(ctx context.Context, s State, c Claim, part task.Accept) (string, error) {
	if part.Human == "" || len(part.Files) == 0 {
		return "", fmt.Errorf("trunk: %q is not a file-backed part", part.Human)
	}
	var folder *task.Folder
	for i := range s.Folders {
		if s.Folders[i].ID() == c.ID {
			folder = &s.Folders[i]
		}
	}
	if folder == nil {
		return "", fmt.Errorf("%w: %s", ErrNotOpen, c.ID)
	}
	tk, _ := task.Parse(*folder)
	blobs := s.Blobs[c.ID]
	if blobs.Task == "" {
		return "", fmt.Errorf("task %q has no task.toml on trunk", c.ID)
	}
	merges, err := t.Merges(ctx, s.Commit, []string{c.Commit})
	if err != nil {
		return "", err
	}
	if err := merges[0].Err(); err != nil {
		return "", err
	}
	rawOut, err := t.repo.Run(ctx, nil, "diff-tree", "-r", "--no-renames", "--ignore-submodules=none", "--raw", "-z", s.Commit, merges[0].Tree)
	if err != nil {
		return "", fmt.Errorf("trunk: diff-tree part %s: %w", part.Human, err)
	}
	allDiffs, err := parseRawDiff(string(rawOut), "")
	if err != nil {
		return "", err
	}
	change := Change{Message: c.Message}
	for _, d := range allDiffs {
		if TaskFile(d.Path) {
			continue
		}
		if !slices.ContainsFunc(part.Files, func(g string) bool { return task.Matches(g, d.Path) }) {
			continue
		}
		if d.NewMode == "000000" {
			change.Remove = append(change.Remove, d.Path)
			continue
		}
		change.Put = append(change.Put, File{Path: d.Path, Mode: d.NewMode, OID: d.NewBlob})
	}
	line := task.Closing{
		Date:     c.Date,
		ID:       c.ID + "/" + part.Human,
		Outcome:  task.Approved,
		TaskBlob: blobs.Task,
		SpecBlob: cmp.Or(blobs.Spec, task.NoBlob),
		Title:    cmp.Or(strings.Join(strings.Fields(tk.Title), " "), c.ID),
	}
	text, err := line.Line()
	if err != nil {
		return "", err
	}
	closedData := append(s.unpackedClosedData(c.ID), text...)
	change.Put = append(change.Put, File{Path: (task.ClosedFile{ID: c.ID}).Path(), Data: closedData})
	return t.commitOn(ctx, s.Commit, s.Commit, change)
}

// Reopen builds a trunk change that writes two reopened closing lines (one for
// <id>/<condName> and one for <id>) with reason as the last column. When id is
// closed as done on trunk, Reopen also restores its task folder (task.toml,
// spec.md, and checks/ if recoverable) from git blobs so the task starts again
// from planned with only that condition open.
func (t *Trunk) Reopen(ctx context.Context, s State, id, condName, reason string, date time.Time) (change Change, wasClosed bool, err error) {
	cleanReason := strings.Join(strings.Fields(reason), " ")
	if cleanReason == "" {
		return Change{}, false, errors.New("reopen reason is missing")
	}
	var folder *task.Folder
	for i := range s.Folders {
		if s.Folders[i].ID() == id {
			folder = &s.Folders[i]
		}
	}
	var taskBlob, specBlob string
	var tk task.Task
	var putFiles []File

	if folder != nil {
		tk, _ = task.Parse(*folder)
		blobs := s.Blobs[id]
		if blobs.Task == "" {
			return Change{}, false, fmt.Errorf("task %q has no task.toml on trunk", id)
		}
		taskBlob = blobs.Task
		specBlob = cmp.Or(blobs.Spec, task.NoBlob)
	} else {
		wasClosed = true
		lines, ok, cerr := s.closedLines(id)
		if !ok {
			return Change{}, false, fmt.Errorf("%w: %s", ErrNotOpen, id)
		}
		if cerr != nil {
			return Change{}, false, cerr
		}
		lastTask, hasTask := task.LastFor(lines, id)
		if !hasTask || lastTask.Outcome != task.Done {
			return Change{}, false, fmt.Errorf("task %q is not closed as done", id)
		}
		if lastTask.TaskBlob == "" || lastTask.TaskBlob == task.NoBlob {
			return Change{}, false, fmt.Errorf("task %q has no task.toml blob to restore", id)
		}
		taskBlob, specBlob = lastTask.TaskBlob, lastTask.SpecBlob
		oids := []string{taskBlob}
		if specBlob != "" && specBlob != task.NoBlob {
			oids = append(oids, specBlob)
		}
		blobsData, berr := t.contents(ctx, oids)
		if berr != nil {
			return Change{}, false, fmt.Errorf("restore blobs for %s: %w", id, berr)
		}
		restored := task.Folder{Dir: tasksDir + "/" + id, TOML: blobsData[0]}
		putFiles = append(putFiles, File{Path: restored.Dir + "/task.toml", Data: blobsData[0]})
		if len(blobsData) > 1 {
			restored.HasSpec = true
			restored.Spec = blobsData[1]
			putFiles = append(putFiles, File{Path: restored.Dir + "/spec.md", Data: blobsData[1]})
		}
		tk, _ = task.Parse(restored)
		// Restore checks/ from the parent of the commit that deleted the task
		// folder when closing it.
		checksFiles, foundDel, cerr := t.restoreChecksFromHistory(ctx, s.Commit, id)
		if cerr != nil {
			return Change{}, true, fmt.Errorf("restore checks for %s: %w", id, cerr)
		}
		if !foundDel && usesSpindleChecks(tk) {
			return Change{}, true, fmt.Errorf("task %q uses $SPINDLE_CHECKS, but its closing commit is not in local git history; run git fetch --unshallow and retry", id)
		}
		if len(checksFiles) > 0 {
			putFiles = append(putFiles, checksFiles...)
		}
	}

	if _, ok := tk.HumanCondition(condName); !ok {
		return Change{}, wasClosed, fmt.Errorf("task %q has no human condition %q", id, condName)
	}

	condLine, err := (task.Closing{
		Date: date, ID: id + "/" + condName, Outcome: task.Reopened,
		TaskBlob: taskBlob, SpecBlob: specBlob, Title: cleanReason,
	}).Line()
	if err != nil {
		return Change{}, wasClosed, err
	}
	taskLine, err := (task.Closing{
		Date: date, ID: id, Outcome: task.Reopened,
		TaskBlob: taskBlob, SpecBlob: specBlob, Title: cleanReason,
	}).Line()
	if err != nil {
		return Change{}, wasClosed, err
	}
	closedData := append(s.unpackedClosedData(id), condLine+taskLine...)
	putFiles = append(putFiles, File{Path: (task.ClosedFile{ID: id}).Path(), Data: closedData})
	return Change{
		Message: fmt.Sprintf("chore(spindle): reopen %s/%s", id, condName),
		Put:     putFiles,
	}, wasClosed, nil
}

func usesSpindleChecks(tk task.Task) bool {
	for _, a := range tk.Accept {
		if strings.Contains(a.Check, "$SPINDLE_CHECKS") || strings.Contains(a.Check, "${SPINDLE_CHECKS}") {
			return true
		}
	}
	return false
}

func (t *Trunk) restoreChecksFromHistory(ctx context.Context, trunkCommit, id string) ([]File, bool, error) {
	checksPrefix := tasksDir + "/" + id + "/checks"
	delCommit, err := t.repo.Git(ctx, "log", "-1", "--diff-filter=D", "--format=%H", trunkCommit, "--", tasksDir+"/"+id+"/task.toml")
	if err != nil {
		return nil, false, err
	}
	if delCommit == "" {
		return nil, false, nil
	}
	parent, err := t.Parent(ctx, delCommit)
	if err != nil {
		return nil, true, err
	}
	if parent == "" {
		return nil, false, nil
	}
	files, err := t.Files(ctx, parent, checksPrefix)
	if err != nil {
		return nil, true, err
	}
	return files, true, nil
}

// PartKey hashes the exact mode, blob OID and path of every non-task file in
// tree matching partGlobs, binding a human approval to the exact content of a
// part. It is invariant to unrelated files and sensitive to any byte, mode,
// addition or deletion within partGlobs.
func (t *Trunk) PartKey(ctx context.Context, tree, partName string, partGlobs []string) (string, error) {
	files, err := t.list(ctx, tree)
	if err != nil {
		return "", err
	}
	var matched []treeFile
	for _, f := range files {
		if TaskFile(f.path) {
			continue
		}
		if slices.ContainsFunc(partGlobs, func(g string) bool { return task.Matches(g, f.path) }) {
			matched = append(matched, f)
		}
	}
	slices.SortFunc(matched, func(a, b treeFile) int { return strings.Compare(a.path, b.path) })
	h := sha256.New()
	fmt.Fprintf(h, "part:%s\x00", partName)
	for _, f := range matched {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", f.mode, f.oid, f.path)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// MatchedFiles returns the sorted non-task paths in commit matching any glob in
// globs.
func (t *Trunk) MatchedFiles(ctx context.Context, commit string, globs []string) ([]string, error) {
	if len(globs) == 0 {
		return nil, nil
	}
	files, err := t.list(ctx, commit)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range files {
		if TaskFile(f.path) {
			continue
		}
		if slices.ContainsFunc(globs, func(g string) bool { return task.Matches(g, f.path) }) {
			out = append(out, f.path)
		}
	}
	slices.Sort(out)
	return out, nil
}
