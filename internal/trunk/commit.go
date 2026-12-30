package trunk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/stanlrt/spindle/internal/task"
)

// File is the content of one file in a commit.
type File struct {
	Path string // slash-separated, from the root of the repository
	Data []byte
	// Exec makes the file executable, as the checks of a task are.
	Exec bool
	// Mode, when non-empty, sets the exact git mode (e.g. "120000" for a
	// symlink, "100755" for an executable, "160000" for a gitlink), overriding
	// Exec.
	Mode string
	// OID, when non-empty, reuses an existing git object ID directly instead of
	// hashing Data.
	OID string
}

// Change is what one commit does.
type Change struct {
	Message string
	// Remove lists files and whole folders. They go before Put is applied.
	Remove []string
	Put    []File
}

// Draft is a task folder on disk that is not on trunk yet.
type Draft struct {
	ID    string
	Files []File
}

// ReadDraft reads a task folder from disk, its checks included. Its name is
// the id of the task.
func ReadDraft(dir string) (Draft, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Draft{}, err
	}
	d := Draft{ID: filepath.Base(dir)}
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir && strings.EqualFold(e.Name(), ".git") {
			return fmt.Errorf("%s: git stores no path with the name .git; let the check create it, or store it under another name", p)
		}
		if e.IsDir() && p != dir {
			return nil
		}
		if p == dir {
			if !e.IsDir() {
				return fmt.Errorf("%s is not a folder", dir)
			}
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file; put a copy of the file there", p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		d.Files = append(d.Files, File{Path: d.dir() + "/" + filepath.ToSlash(rel), Data: data, Exec: info.Mode()&0o100 != 0})
		return nil
	})
	return d, err
}

func (d Draft) dir() string { return tasksDir + "/" + d.ID }

// Folder is the draft as the graph reads it.
func (d Draft) Folder() task.Folder {
	f := task.Folder{Dir: d.dir()}
	for _, file := range d.Files {
		switch file.Path {
		case f.Dir + "/task.toml":
			f.TOML = file.Data
		case f.Dir + "/spec.md":
			f.HasSpec, f.Spec = true, file.Data
		}
	}
	return f
}

// Add puts the drafts on trunk. Each one replaces the whole folder of an open
// task with the same id.
func Add(message string, drafts ...Draft) Change {
	c := Change{Message: message}
	for _, d := range drafts {
		c.Remove = append(c.Remove, d.dir())
		c.Put = append(c.Put, d.Files...)
	}
	return c
}

// retries is how often Commit starts again after trunk moved.
const retries = 3

// Commit puts one commit on trunk and pushes it, never by force. build makes
// the change from the newest trunk, and an error from it ends the call. When
// trunk moves before the push arrives, Commit fetches and calls build again.
//
// It returns the commit that has the change. When the change leaves trunk as it
// is, that is trunk itself. So Add can be repeated after a crash, and Close
// then gives ErrNotOpen.
//
// A push that fails gives ErrMoved, a *RefusedError when the server allows no
// direct push, a *HookError, a *SetupError when pushes go to another repository
// than fetches, or ErrNoAnswer, after which the change may be on trunk or not.
// Before any push, a change that would touch another path gives a
// *DisplacedError.
func (t *Trunk) Commit(ctx context.Context, build func(State) (Change, error)) (string, error) {
	var last *rejection
	var lastBase, lastCommit string
	for try := 0; ; try++ {
		if err := t.Fetch(ctx); err != nil {
			return "", err
		}
		base, err := t.repo.Git(ctx, "rev-parse", "--verify", t.ref()+"^{commit}")
		if err != nil {
			return "", err
		}
		// A race between two pushes can also look like a refusal by the server.
		// Only a refusal with an unmoved and unlocked trunk is one.
		if last != nil && last.byServer && base == lastBase && (!last.locked() || try > retries) {
			return "", t.refused(ctx, lastCommit, last.reason)
		}
		if try > retries {
			if base == lastBase { // git saw a newer trunk, which no fetch finds
				return "", t.elsewhere()
			}
			return "", fmt.Errorf("%w: %s", ErrMoved, last.reason)
		}
		state, err := t.Read(ctx, base)
		if err != nil {
			return "", err
		}
		change, err := build(state)
		if err != nil {
			return "", err
		}
		commit, err := t.commitOn(ctx, base, base, change)
		if err != nil || commit == base {
			return commit, err
		}
		err = t.push(ctx, "refs/heads/"+t.Branch, commit)
		if err == nil {
			// Git moved its local copy already, whatever server the push
			// went to.
			landed, err := t.onTrunk(ctx, commit)
			if err == nil && !landed {
				err = t.elsewhere()
			}
			if err != nil {
				return "", err
			}
			return commit, nil
		}
		var refused *RefusedError
		if errors.As(err, &refused) {
			return "", t.refused(ctx, commit, refused.Reason)
		}
		if !errors.As(err, &last) {
			return "", err
		}
		lastBase, lastCommit = base, commit
		if last.locked() {
			if err := pause(ctx, try); err != nil {
				return "", err
			}
		}
	}
}

// onTrunk fetches trunk and tells whether the commit is on it. After the fetch,
// a commit that this repository does not have is not on trunk.
func (t *Trunk) onTrunk(ctx context.Context, commit string) (bool, error) {
	if err := t.Fetch(ctx); err != nil {
		return false, err
	}
	// The error is read, so it must be in English.
	_, err := t.repo.Run(ctx, []string{"LC_ALL=C"}, "merge-base", "--is-ancestor", commit, t.ref())
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 1 || strings.Contains(err.Error(), "Not a valid commit name "+commit)) {
		return false, nil
	}
	return err == nil, err
}

// Preview returns what trunk would say about the tasks after the change, which
// reaches no commit. The state names the tree that was made.
func (t *Trunk) Preview(ctx context.Context, s State, c Change) (State, error) {
	tree, err := t.apply(ctx, s.Commit, c)
	if err != nil {
		return State{}, err
	}
	return t.Read(ctx, tree)
}

// commitOn applies c to the content of tree and makes one commit of it on top
// of parent. It returns parent when that changes nothing, and the error of guard
// when it changes too much.
func (t *Trunk) commitOn(ctx context.Context, parent, tree string, c Change) (string, error) {
	result, err := t.apply(ctx, tree, c)
	if err != nil {
		return "", err
	}
	before, err := t.repo.Git(ctx, "rev-parse", parent+"^{tree}")
	if err != nil {
		return "", err
	}
	if result == before {
		return parent, nil
	}
	out, err := t.repo.RunInput(ctx, nil, []byte(strings.TrimRight(c.Message, "\n")+"\n"), "commit-tree", result, "-p", parent, "-F", "-")
	return strings.TrimSpace(string(out)), err
}

// apply returns the tree that c makes of the content of tree, or the error of
// guard. A temporary index holds the files meanwhile, so no checkout is
// touched.
func (t *Trunk) apply(ctx context.Context, tree string, c Change) (string, error) {
	dir, err := os.MkdirTemp("", "spindle-index-*")
	if err != nil {
		return "", fmt.Errorf("trunk: temporary index: %w", err)
	}
	defer os.RemoveAll(dir)
	// A warning is read, so it must be in English.
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(dir, "index"), "LC_ALL=C"}
	git := func(input []byte, args ...string) (string, error) {
		// These settings of the user would put shared files or a background
		// process beside the index, and run hooks that are about the index of
		// the user.
		args = append([]string{"-c", "core.splitIndex=false", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)
		out, warnings, err := t.repo.RunWarned(ctx, env, input, args...)
		// update-index skips a path that git does not allow, and succeeds.
		if err == nil && strings.Contains(warnings, "Ignoring path") {
			err = fmt.Errorf("trunk: git does not store every file of the change: %s", warnings)
		}
		return strings.TrimSpace(string(out)), err
	}
	if _, err := git(nil, "read-tree", tree); err != nil {
		return "", err
	}
	var rows bytes.Buffer
	if len(c.Remove) > 0 {
		files, err := t.list(ctx, tree, c.Remove...)
		if err != nil {
			return "", err
		}
		for _, f := range files {
			fmt.Fprintf(&rows, "0 %s\t%s\x00", f.oid, f.path)
		}
	}
	for _, f := range c.Put {
		oid := f.OID
		if oid == "" {
			var err error
			oid, err = git(f.Data, "hash-object", "-w", "--stdin")
			if err != nil {
				return "", err
			}
		}
		// Git gives up on some files that stand where a folder must go, and
		// replaces others. Without them, guard always sees the same.
		for i, r := range f.Path {
			if r == '/' {
				fmt.Fprintf(&rows, "0 %s\t%s\x00", oid, f.Path[:i])
			}
		}
		mode := f.Mode
		if mode == "" {
			mode = "100644"
			if f.Exec {
				mode = "100755"
			}
		}
		fmt.Fprintf(&rows, "%s %s\t%s\x00", mode, oid, f.Path)
	}
	if _, err := git(rows.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	result, err := git(nil, "write-tree")
	if err != nil {
		return "", err
	}
	start, err := git(nil, "rev-parse", tree+"^{tree}")
	if err != nil {
		return "", err
	}
	return result, t.guard(ctx, start, result, c)
}
