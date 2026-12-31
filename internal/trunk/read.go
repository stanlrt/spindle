package trunk

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"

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
