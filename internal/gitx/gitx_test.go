package gitx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a repo with a.txt, sub/b.md and dir/tool.sh committed.
func newRepo(t *testing.T) *Repo {
	t.Helper()
	testutil.GitEnv(t)
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q")
	writeFile(t, filepath.Join(dir, "a.txt"), "alpha\n")
	writeFile(t, filepath.Join(dir, "sub", "b.md"), "beta\n")
	writeFile(t, filepath.Join(dir, "dir", "tool.sh"), "#!/bin/sh\n")
	testutil.RunGit(t, dir, "add", "-A")
	testutil.RunGit(t, dir, "commit", "-q", "-m", "init")
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(resolved)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestOpenAndRunHelpers(t *testing.T) {
	r := newRepo(t)
	sub := filepath.Join(r.Root, "sub")
	r2, err := Open(sub)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Root != r.Root {
		t.Errorf("Open(subdir).Root = %q, want %q", r2.Root, r.Root)
	}

	if _, err := Open(t.TempDir()); err == nil {
		t.Errorf("Open(non-repo) = nil error")
	}

	ctx := context.Background()
	raw, err := r.Run(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(raw, []byte("\n")) {
		t.Errorf("Run must return untrimmed stdout, got %q", raw)
	}
	s, err := r.Git(ctx, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if s != strings.TrimSpace(string(raw)) {
		t.Errorf("Git = %q, want trimmed %q", s, raw)
	}

	if _, err := r.Git(ctx, "no-such-subcommand"); err == nil {
		t.Errorf("failing git command: want error")
	} else if strings.Contains(err.Error(), "\n") {
		t.Errorf("git error spans lines: %q", err)
	}
	if _, err := r.Run(ctx, nil); err == nil {
		t.Errorf("Run with no args: want error, not a panic")
	}
}

func TestRunPassesEnv(t *testing.T) {
	r := newRepo(t)
	raw, err := r.Run(context.Background(), []string{"GIT_AUTHOR_NAME=zed"}, "var", "GIT_AUTHOR_IDENT")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), "zed ") {
		t.Errorf("env not applied: %q", raw)
	}
}

// Git sets such variables for its hooks. They name another repository than the
// one of a Repo.
func TestRunIgnoresTheVariablesOfGit(t *testing.T) {
	r, other := newRepo(t), newRepo(t)
	writeFile(t, filepath.Join(other.Root, "new.txt"), "x\n")
	testutil.RunGit(t, other.Root, "add", "-A")
	ctx := context.Background()
	for name, value := range map[string]string{
		"GIT_DIR": filepath.Join(other.Root, ".git"), "GIT_COMMON_DIR": filepath.Join(other.Root, ".git"),
		"GIT_INDEX_FILE": filepath.Join(other.Root, ".git", "index"), "GIT_WORK_TREE": other.Root,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			if dir, err := r.Git(ctx, "rev-parse", "--absolute-git-dir"); err != nil || dir != filepath.Join(r.Root, ".git") {
				t.Errorf("git folder = %q, %v", dir, err)
			}
			if files, err := r.Git(ctx, "ls-files"); err != nil || strings.Contains(files, "new.txt") {
				t.Errorf("files = %q, %v; want those of the own index", files, err)
			}
			if again, err := Open(r.Root); err != nil || again.Root != r.Root {
				t.Errorf("Open = %+v, %v", again, err)
			}
			for _, entry := range Environ() {
				if strings.HasPrefix(entry, name+"=") {
					t.Errorf("Environ holds %s", entry)
				}
			}
			if out, err := r.Run(ctx, []string{name + "=" + value}, "rev-parse", "--absolute-git-dir"); name == "GIT_DIR" && (err != nil || strings.TrimSpace(string(out)) != value) {
				t.Errorf("the variable of the caller gives %q, %v", out, err)
			}
		})
	}
}

func TestRunUsesTheConfig(t *testing.T) {
	r := newRepo(t)
	testutil.RunGit(t, r.Root, "config", "core.fsmonitor", "true")
	r.Config = []string{"core.fsmonitor=false", "user.name=a b"}
	for key, want := range map[string]string{"core.fsmonitor": "false", "user.name": "a b"} {
		if got, err := r.Git(context.Background(), "config", key); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", key, got, err, want)
		}
	}
}

func TestHeadTreeAndCurrentBranch(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	tree, err := r.HeadTree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}")
	if tree != want {
		t.Errorf("HeadTree = %q, want %q", tree, want)
	}
	br, err := r.CurrentBranch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if br == "" {
		t.Errorf("CurrentBranch empty on a branch")
	}
	testutil.RunGit(t, r.Root, "checkout", "-q", "--detach")
	br, err = r.CurrentBranch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if br != "" {
		t.Errorf("CurrentBranch detached = %q, want empty", br)
	}
}

func TestDiffHelpers(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	base := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}")

	writeFile(t, filepath.Join(r.Root, "a.txt"), "alpha\nmore\nlines\n")
	writeFile(t, filepath.Join(r.Root, "new.go"), "package x\n")
	testutil.RunGit(t, r.Root, "add", "-A")
	testutil.RunGit(t, r.Root, "commit", "-q", "-m", "change")
	head := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}")

	names, err := r.DiffNames(ctx, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "a.txt,new.go" {
		t.Errorf("DiffNames = %q", names)
	}
	names, err = r.DiffNames(ctx, base, head, "*.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "new.go" {
		t.Errorf("DiffNames glob = %q, want new.go", names)
	}

	eq, err := r.DiffQuiet(ctx, head, head)
	if err != nil || !eq {
		t.Errorf("DiffQuiet(same) = %v, %v; want true", eq, err)
	}
	eq, err = r.DiffQuiet(ctx, base, head)
	if err != nil || eq {
		t.Errorf("DiffQuiet(different) = %v, %v; want false", eq, err)
	}
	eq, err = r.DiffQuiet(ctx, base, head, "sub/**")
	if err != nil || !eq {
		t.Errorf("DiffQuiet(scoped to unchanged) = %v, %v; want true", eq, err)
	}

	// a.txt +2 lines and new.go +1 line: changed lines, not files.
	n, err := r.DiffNumstatLines(ctx, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("DiffNumstatLines = %d, want 3", n)
	}
	n, err = r.DiffNumstatLines(ctx, base, head, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("DiffNumstatLines scoped = %d, want 2", n)
	}

	// A binary file has no line counts and adds 0.
	if err := os.WriteFile(filepath.Join(r.Root, "bin.dat"), []byte{0, 1, 2, 0, 255}, 0o644); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, r.Root, "add", "-A")
	testutil.RunGit(t, r.Root, "commit", "-q", "-m", "binary")
	withBin := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}")
	n, err = r.DiffNumstatLines(ctx, head, withBin)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("binary-only DiffNumstatLines = %d, want 0", n)
	}
	n, err = r.DiffNumstatLines(ctx, base, withBin)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("DiffNumstatLines with binary = %d, want 3", n)
	}
}

// Literal file paths with wildcard characters select only that file, and a
// pathspec that already carries magic is passed to git unchanged.
func TestDiffNamesLiteralAndMagicPathspecs(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	base := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}")

	writeFile(t, filepath.Join(r.Root, "app", "[id]", "page.tsx"), "page\n")
	writeFile(t, filepath.Join(r.Root, "app", "i", "page.tsx"), "other\n")
	writeFile(t, filepath.Join(r.Root, "new.go"), "package x\n")
	testutil.RunGit(t, r.Root, "add", "-A")
	testutil.RunGit(t, r.Root, "commit", "-q", "-m", "brackets")
	head := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}")

	names, err := r.DiffNames(ctx, base, head, glob.LiteralPathspec("app/[id]/page.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "app/[id]/page.tsx" {
		t.Errorf("DiffNames literal = %q, want only app/[id]/page.tsx", names)
	}

	names, err = r.DiffNames(ctx, base, head, ":(glob)*.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "new.go" {
		t.Errorf("DiffNames magic pathspec = %q, want new.go", names)
	}
}

func TestSnapshotCleanEqualsHeadTree(t *testing.T) {
	r := newRepo(t)
	snap, err := r.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}"); snap != want {
		t.Errorf("clean snapshot = %q, want HEAD tree %q", snap, want)
	}
}

// A same-size overwrite within the same second/tick as the real index must
// still be detected when Snapshot runs later: seeding the temp index must
// preserve the real index's mtime so git's racy-git check still triggers.
func TestSnapshotDetectsSameSecondSameSizeEdit(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	testutil.RunGit(t, r.Root, "config", "core.trustctime", "false")
	past := time.Now().Add(-5 * time.Second).Truncate(time.Second)
	path := filepath.Join(r.Root, "a.txt")
	writeFile(t, path, "one\n")
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, r.Root, "add", "a.txt")
	testutil.RunGit(t, r.Root, "commit", "-q", "-m", "one")
	before := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}")

	indexPath := filepath.Join(r.Root, ".git", "index")
	if err := os.Chtimes(indexPath, past, past); err != nil {
		t.Fatal(err)
	}
	// Same byte length and same mtime as the real index entry: only racy-git
	// (entry mtime >= index mtime) forces git to hash the working file.
	writeFile(t, path, "two\n")
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}

	snap, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap == before {
		t.Fatalf("Snapshot returned stale tree %q after same-second same-size edit", snap)
	}
	if body := testutil.RunGit(t, r.Root, "show", snap+":a.txt"); body != "two" {
		t.Errorf("snapshot a.txt = %q, want %q", body, "two")
	}
}

func TestSnapshotUntrackedAndDeleted(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	writeFile(t, filepath.Join(r.Root, "fresh.txt"), "new\n")
	if err := os.Remove(filepath.Join(r.Root, "a.txt")); err != nil {
		t.Fatal(err)
	}
	snap, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files := testutil.RunGit(t, r.Root, "ls-tree", "-r", "--name-only", snap)
	if !strings.Contains(files, "fresh.txt") {
		t.Errorf("untracked file missing from snapshot:\n%s", files)
	}
	if strings.Contains(files, "a.txt") {
		t.Errorf("deleted file still in snapshot:\n%s", files)
	}
}

func TestSnapshotLeavesRealIndexUntouched(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	writeFile(t, filepath.Join(r.Root, "fresh.txt"), "new\n")
	indexPath := filepath.Join(r.Root, ".git", "index")
	before, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("real index changed by Snapshot")
	}
}

func TestSnapshotExcludesWorkspace(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	writeFile(t, filepath.Join(r.Root, workspace.Dir, "runs", "x", "state.json"), "{}\n")
	if _, err := workspace.Scratch(r.Root); err != nil {
		t.Fatal(err)
	}
	snap, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files := testutil.RunGit(t, r.Root, "ls-tree", "-r", "--name-only", snap)
	if strings.Contains(files, workspace.Dir) {
		t.Errorf("workspace content in snapshot:\n%s", files)
	}
}

func TestSnapshotKeepsModeUnderFileModeFalse(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	testutil.RunGit(t, r.Root, "config", "core.fileMode", "false")
	tool := filepath.Join(r.Root, "dir", "tool.sh")
	if err := os.Chmod(tool, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.RunGit(t, r.Root, "update-index", "--chmod=+x", "dir/tool.sh")
	testutil.RunGit(t, r.Root, "add", "-A")
	testutil.RunGit(t, r.Root, "commit", "-q", "-m", "exec")
	// Drop the mode bit on disk: with fileMode=false git must still keep 100755.
	if err := os.Chmod(tool, 0o644); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(r.Root, "a.txt"), "changed\n")

	snap, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ls := testutil.RunGit(t, r.Root, "ls-tree", snap, "dir/tool.sh")
	if !strings.HasPrefix(ls, "100755 ") {
		t.Errorf("tool.sh mode in snapshot = %q, want 100755", ls)
	}
	diff := testutil.RunGit(t, r.Root, "diff", "HEAD^{tree}", snap)
	if strings.Contains(diff, "old mode") {
		t.Errorf("diff shows mode change:\n%s", diff)
	}
}

func TestSnapshotCommandPrintsSHA(t *testing.T) {
	r := newRepo(t)
	t.Chdir(r.Root)
	var out, errOut bytes.Buffer
	code := snapshotMain(context.Background(), nil, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit = %d, stderr %q", code, errOut.String())
	}
	want := testutil.RunGit(t, r.Root, "rev-parse", "HEAD^{tree}")
	if strings.TrimSpace(out.String()) != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
	if code := snapshotMain(context.Background(), []string{"extra"}, &out, &errOut); code != 2 {
		t.Errorf("extra args exit = %d, want 2", code)
	}
}

func TestOpenCwd(t *testing.T) {
	r := newRepo(t)
	sub := filepath.Join(r.Root, "sub")
	t.Chdir(sub)
	got, wd, err := OpenCwd()
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != r.Root {
		t.Errorf("Root = %q, want %q", got.Root, r.Root)
	}
	if rwd, _ := filepath.EvalSymlinks(wd); rwd != sub {
		t.Errorf("wd = %q, want %q", wd, sub)
	}
	t.Chdir(t.TempDir())
	if _, _, err := OpenCwd(); err == nil {
		t.Error("OpenCwd outside a repository succeeded")
	}
}

// A git failure is an error, not "different".
func TestDiffQuietErrorPath(t *testing.T) {
	r := newRepo(t)
	same, err := r.DiffQuiet(context.Background(), "no-such-rev", "HEAD")
	if err == nil || same {
		t.Errorf("DiffQuiet with a bad revision = %v, %v; want an error", same, err)
	}
}

func TestRunInput(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	want := testutil.RunGit(t, r.Root, "rev-parse", "HEAD:a.txt")
	out, err := r.RunInput(ctx, nil, []byte("alpha\n"), "hash-object", "--stdin")
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Errorf("hash-object = %q, %v; want %s", out, err, want)
	}
	// diff exits with 1 when the files differ, and its output still counts.
	out, err = r.RunInput(ctx, nil, nil, "diff", "--no-index", "--name-only", "a.txt", "sub/b.md")
	if err == nil || !strings.Contains(string(out), "b.md") {
		t.Errorf("failed command: out %q, err %v; want both", out, err)
	}
}

// A git that ends with its context must take its lock files along, or the next
// command in the repository fails.
func TestEndedRunLeavesNoLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows cannot ask a process to end")
	}
	r := newRepo(t)
	writeFile(t, filepath.Join(r.Root, "a.txt"), "changed\n")
	// git commit -a holds the lock of the index while the editor runs. The
	// editor ends when its file is gone.
	open := filepath.Join(t.TempDir(), "open")
	env := []string{"GIT_EDITOR=touch '" + open + "'; while [ -e '" + open + "' ]; do sleep 0.02; done; :"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx, env, "commit", "-a")
		done <- err
	}()
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	waitFor(t, "the editor", func() bool { return exists(open) })
	lock := filepath.Join(r.Root, ".git", "index.lock")
	if !exists(lock) {
		t.Fatal("git holds no lock; the test proves nothing")
	}
	cancel()
	waitFor(t, "the end of the lock", func() bool { return !exists(lock) })
	if err := os.Remove(open); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the end of the context", err)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited too long for %s", what)
		}
	}
}
