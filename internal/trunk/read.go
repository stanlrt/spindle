package trunk

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/task"
)

// The places of the control files in a repository.
const (
	tasksDir   = "docs/spindle/tasks"
	closedDir  = "docs/spindle/closed"
	closedFile = task.PackedClosedPath
	// ControlFile holds the settings of the control plane at the repo root.
	ControlFile = ".spindle.toml"
)

// State is what one commit says about the tasks.
type State struct {
	// Commit is the commit or tree that was read.
	Commit string
	// Folders holds the open tasks and Closed the merged closing records
	// (older packed docs/spindle/closed.tsv plus newer docs/spindle/closed/<id>.tsv).
	Folders        []task.Folder
	Closed         []task.ClosedFile
	PackedClosed   []byte
	UnpackedClosed []task.ClosedFile
	ClosedProblems []task.Problem
	// Blobs names the files of each open task as git objects.
	Blobs map[string]Blobs
	// Control is the content of .spindle.toml. A missing file is empty, because
	// both mean that every setting has its default.
	Control []byte
}

// Blobs are the object ids of the files of a task and of its folder checks/. ""
// stands for what is missing.
type Blobs struct{ Task, Spec, Checks string }

// Read reads the tasks, the closing files and .spindle.toml from a commit or
// tree, with two git processes.
func (t *Trunk) Read(ctx context.Context, commit string) (State, error) {
	// With -t, the list has the folders too. It names the one with the checks as
	// a single object.
	files, err := t.lsTree(ctx, commit, []string{"-t"}, tasksDir, closedDir, closedFile, ControlFile)
	if err != nil {
		return State{}, err
	}
	s := State{Commit: commit, Blobs: map[string]Blobs{}}
	var wanted []string
	var use []func(data []byte) // one for each wanted object
	want := func(f treeFile, u func([]byte)) { wanted, use = append(wanted, f.oid), append(use, u) }
	for _, f := range files {
		if f.kind == "commit" {
			continue // a submodule has no content here
		}
		if f.kind == "tree" {
			if id, name, _ := taskFile(f.path); name == "checks" {
				blobs := s.Blobs[id]
				blobs.Checks = f.oid
				s.Blobs[id] = blobs
			}
			continue
		}
		if id, name, ok := taskFile(f.path); ok {
			// All files of a folder follow each other.
			if n := len(s.Folders); n == 0 || s.Folders[n-1].ID() != id {
				s.Folders = append(s.Folders, task.Folder{Dir: tasksDir + "/" + id})
			}
			i, blobs := len(s.Folders)-1, s.Blobs[id]
			switch name {
			case "task.toml":
				blobs.Task = f.oid
				want(f, func(b []byte) { s.Folders[i].TOML = b })
			case "spec.md":
				blobs.Spec = f.oid
				s.Folders[i].HasSpec = true
				want(f, func(b []byte) { s.Folders[i].Spec = b })
			}
			s.Blobs[id] = blobs
			continue
		}
		if f.path == ControlFile {
			want(f, func(b []byte) { s.Control = b })
			continue
		}
		if f.path == closedFile {
			want(f, func(b []byte) { s.PackedClosed = b })
			continue
		}
		if id, ok := strings.CutSuffix(path.Base(f.path), ".tsv"); ok && path.Dir(f.path) == closedDir {
			i := len(s.UnpackedClosed)
			s.UnpackedClosed = append(s.UnpackedClosed, task.ClosedFile{ID: id})
			want(f, func(b []byte) { s.UnpackedClosed[i].Data = b })
		}
	}
	contents, err := t.contents(ctx, wanted)
	if err != nil {
		return State{}, err
	}
	for i, u := range use {
		u(contents[i])
	}
	s.Closed, s.ClosedProblems = task.ReadClosed(s.PackedClosed, s.UnpackedClosed)
	return s, nil
}

// taskFile splits the path of a file in a task folder.
func taskFile(p string) (id, name string, ok bool) {
	rest, ok := strings.CutPrefix(p, tasksDir+"/")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, "/")
}

// TaskFile reports whether p belongs to an open or a closed task. Adding,
// changing and closing tasks changes nothing else, so no check of the
// repository depends on such a file.
func TaskFile(p string) bool {
	return inside(p, tasksDir) || inside(p, closedDir) || p == closedDir+".tsv"
}

// Entry is one file, symlink or submodule in a tree.
type Entry struct {
	Path string
	Mode string // as git writes it, such as "100755"
	OID  string // the object with the content
}

// Entries returns all that a commit or tree holds, sorted by path.
func (t *Trunk) Entries(ctx context.Context, commit string) ([]Entry, error) {
	files, err := t.list(ctx, commit)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, len(files))
	for i, f := range files {
		out[i] = Entry{Path: f.path, Mode: f.mode, OID: f.oid}
	}
	return out, nil
}

// Files reads the files under a folder of a commit or tree, sorted by path. It
// refuses a symlink or submodule, whose content is not in the folder.
func (t *Trunk) Files(ctx context.Context, commit, folder string) ([]File, error) {
	files, err := t.list(ctx, commit, folder)
	if err != nil {
		return nil, err
	}
	var oids []string
	for _, f := range files {
		if !strings.HasPrefix(f.mode, "100") {
			return nil, fmt.Errorf("trunk: %s is not a regular file; put a copy of the file there", f.path)
		}
		oids = append(oids, f.oid)
	}
	contents, err := t.contents(ctx, oids)
	if err != nil {
		return nil, err
	}
	var out []File
	for i, f := range files {
		out = append(out, File{Path: f.path, Data: contents[i], Exec: f.mode == "100755"})
	}
	return out, nil
}

// treeFile is one entry of a tree.
type treeFile struct {
	mode, oid, path string
	// kind is that of the object: blob, commit for a submodule, or tree.
	kind string
}

// list returns the files and submodules under the given files and folders of a
// commit or tree.
func (t *Trunk) list(ctx context.Context, tree string, paths ...string) ([]treeFile, error) {
	return t.lsTree(ctx, tree, nil, paths...)
}

func (t *Trunk) lsTree(ctx context.Context, tree string, options []string, paths ...string) ([]treeFile, error) {
	args := append([]string{"ls-tree", "-r", "-z", "--full-tree"}, options...)
	out, err := t.repo.Run(ctx, nil, append(append(args, tree, "--"), paths...)...)
	if err != nil {
		return nil, err
	}
	var files []treeFile
	for _, row := range splitNUL(out) {
		meta, name, _ := strings.Cut(row, "\t")
		col := strings.Fields(meta)
		if len(col) != 3 {
			return nil, fmt.Errorf("trunk: unexpected ls-tree row %q", row)
		}
		files = append(files, treeFile{mode: col[0], oid: col[2], path: name, kind: col[1]})
	}
	return files, nil
}

// diff is one file, symlink or submodule that differs between two trees.
type diff struct {
	path    string
	oldMode string // as git writes it, "000000" for a new path
	gone    bool
}

// compare returns what differs between one tree and each of the others. All of
// them are object ids of trees.
func (t *Trunk) compare(ctx context.Context, base string, trees []string) ([][]diff, error) {
	if len(trees) == 0 {
		return nil, nil
	}
	var input strings.Builder
	for _, tree := range trees {
		fmt.Fprintf(&input, "%s %s\n", base, tree)
	}
	// diff-tree also reads the index of the user, which must start no hook. A
	// repository can hide its submodules from every diff.
	out, err := t.repo.RunInput(ctx, nil, []byte(input.String()), "-c", "core.fsmonitor=false", "diff-tree", "--stdin", "-r", "-z", "--raw", "--no-renames", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	// Each pair starts with a line that repeats it. Then follow a word that
	// begins with ":" and a path for each difference.
	rest := string(out)
	all := make([][]diff, len(trees))
	for i, tree := range trees {
		head := base + " " + tree + "\n"
		var ok bool
		if rest, ok = strings.CutPrefix(rest, head); !ok {
			return nil, fmt.Errorf("trunk: diff-tree gave no result for %q", head)
		}
		for strings.HasPrefix(rest, ":") {
			word := strings.SplitN(rest, "\x00", 3)
			col := strings.Fields(word[0]) // both modes, both objects and a letter
			if len(word) != 3 || len(col) != 5 {
				return nil, fmt.Errorf("trunk: unexpected diff-tree row %q", rest)
			}
			all[i] = append(all[i], diff{path: word[1], oldMode: col[0][1:], gone: col[4] == "D"})
			rest = word[2]
		}
	}
	return all, nil
}

// CatBlobs returns the raw bytes of each git blob OID, in order.
func (t *Trunk) CatBlobs(ctx context.Context, oids []string) ([][]byte, error) {
	return t.contents(ctx, oids)
}

// contents returns the content of each blob, in order.
func (t *Trunk) contents(ctx context.Context, oids []string) ([][]byte, error) {
	if len(oids) == 0 {
		return nil, nil
	}
	rest, err := t.repo.RunInput(ctx, nil, []byte(strings.Join(oids, "\n")+"\n"), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	out := make([][]byte, len(oids))
	for i, oid := range oids {
		header, body, _ := bytes.Cut(rest, []byte("\n"))
		var size int
		if _, err := fmt.Sscanf(string(header), oid+" blob %d", &size); err != nil || len(body) <= size {
			return nil, fmt.Errorf("trunk: cannot read object %s: %q", oid, header)
		}
		out[i], rest = body[:size:size], body[size+1:] // a newline follows the content
	}
	return out, nil
}

// splitNUL splits output in which every entry ends with NUL.
func splitNUL(out []byte) []string {
	if len(out) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// NormalizeAuthor normalizes a git author's email (preferred) or name to
// lowercase trimmed form.
func NormalizeAuthor(email, name string) string {
	if e := strings.ToLower(strings.TrimSpace(email)); e != "" {
		return e
	}
	return strings.ToLower(strings.TrimSpace(name))
}

// AuthorIdent returns the normalized lowercase author email and name that git
// would use for a commit created now (matching git commit-tree's identity
// resolution: GIT_AUTHOR_IDENT -> GIT_AUTHOR_EMAIL/NAME -> git config).
func (t *Trunk) AuthorIdent(ctx context.Context) (email, name string) {
	if out, err := t.repo.Git(ctx, "var", "GIT_AUTHOR_IDENT"); err == nil && out != "" {
		if open := strings.LastIndex(out, "<"); open >= 0 {
			if close := strings.Index(out[open+1:], ">"); close >= 0 {
				name = strings.ToLower(strings.TrimSpace(out[:open]))
				email = strings.ToLower(strings.TrimSpace(out[open+1 : open+1+close]))
				return email, name
			}
		}
	}
	email = strings.ToLower(strings.TrimSpace(os.Getenv("GIT_AUTHOR_EMAIL")))
	name = strings.ToLower(strings.TrimSpace(os.Getenv("GIT_AUTHOR_NAME")))
	if email == "" {
		if v, err := t.repo.Git(ctx, "config", "--get", "user.email"); err == nil {
			email = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if name == "" {
		if v, err := t.repo.Git(ctx, "config", "--get", "user.name"); err == nil {
			name = strings.ToLower(strings.TrimSpace(v))
		}
	}
	return email, name
}

// TaskMeta reads git-derived metadata (latest commit author and earliest
// commit timestamp) for every open task ID in openIDs at commit, using at most
// one git log invocation on the common path (plus a single batched fallback for
// any open tasks older than 1000 commits under docs/spindle/tasks). When
// openIDs is empty, it makes zero git calls.
func (t *Trunk) TaskMeta(ctx context.Context, commit string, openIDs []string) (map[string]task.TaskMeta, error) {
	if len(openIDs) == 0 || commit == "" {
		return map[string]task.TaskMeta{}, nil
	}
	wanted := make(map[string]bool, len(openIDs))
	for _, id := range openIDs {
		wanted[id] = true
	}
	out, err := t.repo.Run(
		ctx,
		[]string{"LC_ALL=C"},
		"-c", "core.quotepath=false",
		"log", "--max-count=1000", "--format=%x1e%ae%x1f%an%x1f%ct", "--name-only", commit, "--", tasksDir,
	)
	if err != nil {
		return nil, err
	}
	meta := make(map[string]task.TaskMeta, len(openIDs))
	parseTaskMetaLog(out, wanted, meta)

	var missingPaths []string
	missingWanted := map[string]bool{}
	for _, id := range openIDs {
		if _, ok := meta[id]; !ok && !missingWanted[id] {
			missingWanted[id] = true
			missingPaths = append(missingPaths, tasksDir+"/"+id)
		}
	}
	if len(missingPaths) > 0 {
		args := append(
			[]string{"-c", "core.quotepath=false", "log", "--format=%x1e%ae%x1f%an%x1f%ct", "--name-only", commit, "--"},
			missingPaths...,
		)
		fbOut, fbErr := t.repo.Run(ctx, []string{"LC_ALL=C"}, args...)
		if fbErr != nil {
			return nil, fbErr
		}
		parseTaskMetaLog(fbOut, missingWanted, meta)
	}
	return meta, nil
}

func parseTaskMetaLog(out []byte, wanted map[string]bool, meta map[string]task.TaskMeta) {
	for _, block := range strings.Split(string(out), "\x1e") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		header, rest, _ := strings.Cut(block, "\n")
		parts := strings.SplitN(header, "\x1f", 3)
		if len(parts) != 3 {
			continue
		}
		author := NormalizeAuthor(parts[0], parts[1])
		var commitTime time.Time
		if ts, perr := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64); perr == nil && ts > 0 {
			commitTime = time.Unix(ts, 0).UTC()
		}
		seenInCommit := map[string]bool{}
		for line := range strings.Lines(rest) {
			p := strings.TrimSpace(line)
			if p == "" {
				continue
			}
			id, _, ok := taskFile(p)
			if !ok || !wanted[id] || seenInCommit[id] {
				continue
			}
			seenInCommit[id] = true
			m := meta[id]
			if m.Author == "" && author != "" {
				m.Author = author
			}
			if !commitTime.IsZero() && (m.QueuedAt.IsZero() || commitTime.Before(m.QueuedAt)) {
				m.QueuedAt = commitTime
			}
			meta[id] = m
		}
	}
}
