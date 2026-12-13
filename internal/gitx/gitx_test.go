package gitx

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/workspace"
)

func gitEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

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
	gitEnv(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	writeFile(t, filepath.Join(dir, "a.txt"), "alpha\n")
	writeFile(t, filepath.Join(dir, "sub", "b.md"), "beta\n")
	writeFile(t, filepath.Join(dir, "dir", "tool.sh"), "#!/bin/sh\n")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "init")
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

func TestHeadTreeAndCurrentBranch(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	tree, err := r.HeadTree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := runGit(t, r.Root, "rev-parse", "HEAD^{tree}")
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
	runGit(t, r.Root, "checkout", "-q", "--detach")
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
	base := runGit(t, r.Root, "rev-parse", "HEAD^{tree}")

	writeFile(t, filepath.Join(r.Root, "a.txt"), "alpha\nmore\nlines\n")
	writeFile(t, filepath.Join(r.Root, "new.go"), "package x\n")
	runGit(t, r.Root, "add", "-A")
	runGit(t, r.Root, "commit", "-q", "-m", "change")
	head := runGit(t, r.Root, "rev-parse", "HEAD^{tree}")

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
	runGit(t, r.Root, "add", "-A")
	runGit(t, r.Root, "commit", "-q", "-m", "binary")
	withBin := runGit(t, r.Root, "rev-parse", "HEAD^{tree}")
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
	base := runGit(t, r.Root, "rev-parse", "HEAD^{tree}")

	writeFile(t, filepath.Join(r.Root, "app", "[id]", "page.tsx"), "page\n")
	writeFile(t, filepath.Join(r.Root, "app", "i", "page.tsx"), "other\n")
	writeFile(t, filepath.Join(r.Root, "new.go"), "package x\n")
	runGit(t, r.Root, "add", "-A")
	runGit(t, r.Root, "commit", "-q", "-m", "brackets")
	head := runGit(t, r.Root, "rev-parse", "HEAD^{tree}")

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
	if want := runGit(t, r.Root, "rev-parse", "HEAD^{tree}"); snap != want {
		t.Errorf("clean snapshot = %q, want HEAD tree %q", snap, want)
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
	files := runGit(t, r.Root, "ls-tree", "-r", "--name-only", snap)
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
	files := runGit(t, r.Root, "ls-tree", "-r", "--name-only", snap)
	if strings.Contains(files, workspace.Dir) {
		t.Errorf("workspace content in snapshot:\n%s", files)
	}
}

func TestSnapshotKeepsModeUnderFileModeFalse(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	runGit(t, r.Root, "config", "core.fileMode", "false")
	tool := filepath.Join(r.Root, "dir", "tool.sh")
	if err := os.Chmod(tool, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, r.Root, "update-index", "--chmod=+x", "dir/tool.sh")
	runGit(t, r.Root, "add", "-A")
	runGit(t, r.Root, "commit", "-q", "-m", "exec")
	// Drop the mode bit on disk: with fileMode=false git must still keep 100755.
	if err := os.Chmod(tool, 0o644); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(r.Root, "a.txt"), "changed\n")

	snap, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ls := runGit(t, r.Root, "ls-tree", snap, "dir/tool.sh")
	if !strings.HasPrefix(ls, "100755 ") {
		t.Errorf("tool.sh mode in snapshot = %q, want 100755", ls)
	}
	diff := runGit(t, r.Root, "diff", "HEAD^{tree}", snap)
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
	want := runGit(t, r.Root, "rev-parse", "HEAD^{tree}")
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
