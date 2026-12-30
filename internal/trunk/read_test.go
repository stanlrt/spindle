package trunk

import (
	"context"
	"slices"
	"testing"

	"github.com/stanlrt/spindle/internal/task"
)

func TestRead(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()

	empty := c.state()
	if len(empty.Folders)+len(empty.Closed)+len(empty.Control) != 0 {
		t.Errorf("state of a new repository = %+v, want nothing", empty)
	}

	stub := Draft{ID: "a-stub", Files: []File{{Path: tasksDir + "/a-stub/task.toml", Data: []byte("title = \"S\"\n")}}}
	onlyChecks := Draft{ID: "odd", Files: []File{{Path: tasksDir + "/odd/checks/x.sh"}}}
	full, noNewline := draft("a"), draft("b")
	noNewline.Files[1].Data = nil // an empty spec is there, and invalid
	change := Add("docs: add", full, stub, noNewline, onlyChecks)
	closed := "2027-01-08\tz\tdone\t0123456789abcdef0123456789abcdef01234567\t-\tZ"
	change.Put = append(change.Put,
		File{Path: "docs/spindle/closed/z.tsv", Data: []byte(closed)}, // no newline at the end
		File{Path: "docs/spindle/closed/readme.md", Data: []byte("x")},
		File{Path: "docs/spindle/closed/deep/y.tsv", Data: []byte("x")},
		File{Path: "docs/spindle/tasks/README.md", Data: []byte("x")},
		File{Path: "docs/spindle/control.toml", Data: []byte("max_tasks = 3\n")},
		File{Path: "docs/spindle/control.toml.bak", Data: []byte("x")},
	)
	commit, err := c.Commit(ctx, func(State) (Change, error) { return change, nil })
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Read(ctx, commit)
	if err != nil {
		t.Fatal(err)
	}

	byID := map[string]task.Folder{}
	for _, f := range got.Folders {
		byID[f.ID()] = f
	}
	if len(got.Folders) != 4 || len(byID) != 4 {
		t.Fatalf("folders = %v, want a, a-stub, b and odd", got.Folders)
	}
	if f := byID["a"]; f.Dir != tasksDir+"/a" || string(f.TOML) != string(full.Files[0].Data) || !f.HasSpec || string(f.Spec) != "# Spec of a\n" {
		t.Errorf("a = %+v", f)
	}
	if f := byID["a-stub"]; f.HasSpec || len(f.TOML) == 0 {
		t.Errorf("a-stub = %+v, want a stub", f)
	}
	if f := byID["b"]; !f.HasSpec || len(f.Spec) != 0 {
		t.Errorf("b = %+v, want an empty spec", f)
	}
	if f := byID["odd"]; f.HasSpec || f.TOML != nil || got.Blobs["odd"] != (Blobs{Checks: got.Blobs["odd"].Checks}) {
		t.Errorf("odd = %+v with %+v, want a folder without files", f, got.Blobs["odd"])
	}
	want := Blobs{
		Task:   c.git("rev-parse", commit+":"+tasksDir+"/a/task.toml"),
		Spec:   c.git("rev-parse", commit+":"+tasksDir+"/a/spec.md"),
		Checks: c.git("rev-parse", commit+":"+tasksDir+"/a/checks"),
	}
	if got.Blobs["a"] != want {
		t.Errorf("blobs of a = %+v, want %+v", got.Blobs["a"], want)
	}
	if got.Blobs["a-stub"].Checks != "" {
		t.Errorf("blobs of a-stub = %+v, but it has no checks", got.Blobs["a-stub"])
	}
	if len(got.Closed) != 1 || got.Closed[0].ID != "z" || string(got.Closed[0].Data) != closed {
		t.Errorf("closed = %q, want only z", got.Closed)
	}
	if string(got.Control) != "max_tasks = 3\n" {
		t.Errorf("control = %q", got.Control)
	}

	// The graph takes the state as it is.
	g := task.NewGraph(got.Folders, got.Closed)
	if p := g.Problems("a"); len(p) != 0 {
		t.Errorf("problems of a = %v", p)
	}
	if p := g.Problems("odd"); len(p) == 0 {
		t.Error("a folder without task.toml counts as valid")
	}

	// A tree can be read as well, for a check before a commit exists.
	tree, err := c.Read(ctx, c.git("rev-parse", commit+"^{tree}"))
	if err != nil || !slices.EqualFunc(tree.Folders, got.Folders, func(a, b task.Folder) bool { return a.Dir == b.Dir }) {
		t.Errorf("state of the tree = %+v, %v; want that of the commit", tree, err)
	}
	if _, err := c.Read(ctx, "0123456789abcdef0123456789abcdef01234567"); err == nil {
		t.Error("a missing commit was read")
	}
}

func TestEntriesAndFiles(t *testing.T) {
	ctx := context.Background()
	c := newServer(t).clone()
	change := Change{Message: "chore: add", Put: []File{
		{Path: "conf/b", Data: []byte("b")}, {Path: "conf/a/run", Data: []byte("#!/bin/sh\n\x00"), Exec: true}, {Path: "conf-other", Data: []byte("x")}, {Path: "conf/empty"},
	}}
	commit, err := c.Commit(ctx, func(State) (Change, error) { return change, nil })
	if err != nil {
		t.Fatal(err)
	}
	files, err := c.Files(ctx, commit, "conf")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 || files[0].Path != "conf/a/run" || !files[0].Exec || string(files[0].Data) != "#!/bin/sh\n\x00" || files[1].Path != "conf/b" || files[1].Exec || len(files[2].Data) != 0 {
		t.Errorf("Files = %+v", files)
	}
	if none, err := c.Files(ctx, commit, "missing"); err != nil || len(none) != 0 {
		t.Errorf("Files of a missing folder = %v, %v", none, err)
	}
	entries, err := c.Entries(ctx, commit)
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{"app.txt", "100644", c.git("rev-parse", commit+":app.txt")}, {"conf-other", "100644", c.git("rev-parse", commit+":conf-other")},
		{"conf/a/run", "100755", c.git("rev-parse", commit+":conf/a/run")}, {"conf/b", "100644", c.git("rev-parse", commit+":conf/b")},
		{"conf/empty", "100644", c.git("rev-parse", commit+":conf/empty")}, {"other.txt", "100644", c.git("rev-parse", commit+":other.txt")},
	}
	if !slices.Equal(entries, want) {
		t.Errorf("Entries = %+v\nwant      %+v", entries, want)
	}

	c.entry("120000", "conf/link")
	if _, err := c.Files(ctx, c.state().Commit, "conf"); err == nil {
		t.Error("Files read a symlink as a file")
	}
}

func TestTaskFile(t *testing.T) {
	for p, want := range map[string]bool{
		"docs/spindle/tasks/a/task.toml": true, "docs/spindle/closed/a.tsv": true, "docs/spindle/closed.tsv": true,
		"docs/spindle/control.toml": false, "docs/spindle/gates/a/gate.toml": false, "docs/spindle/tasks.md": false, "x/docs/spindle/tasks/a": false,
	} {
		if TaskFile(p) != want {
			t.Errorf("TaskFile(%q) = %t", p, !want)
		}
	}
}

func TestPreviewReadsAChangeWithoutACommit(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	c.add(draft("a"), draft("b"))
	before := c.state()

	changed := draft("a")
	changed.Files[2].Data = []byte("#!/bin/sh\nexit 1\n")
	got, err := c.Preview(ctx, before, Add("docs: change a", changed))
	if err != nil {
		t.Fatal(err)
	}
	was, is := before.Blobs["a"], got.Blobs["a"]
	if is.Task != was.Task || is.Spec != was.Spec || is.Checks == was.Checks || is.Checks == "" {
		t.Errorf("blobs of a = %+v, want those of trunk %+v with other checks", is, was)
	}
	if got.Blobs["b"] != before.Blobs["b"] {
		t.Errorf("blobs of b = %+v, want %+v", got.Blobs["b"], before.Blobs["b"])
	}
	if s.tip() != before.Commit {
		t.Error("a preview changed trunk")
	}
	commit := c.add(changed)
	if after := c.state(); after.Commit != commit || after.Blobs["a"] != is {
		t.Errorf("blobs of a after the commit = %+v, want those of the preview %+v", after.Blobs["a"], is)
	}
}
