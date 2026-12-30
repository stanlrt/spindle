package gitx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/workspace"
)

// Snapshot writes the working tree as a tree object without touching the
// real index, a branch or a commit, and returns its SHA. Untracked files that
// .gitignore does not exclude are included; the workspace self-ignores, so
// .spindle/ never appears.
func (r *Repo) Snapshot(ctx context.Context) (string, error) {
	scratch, err := workspace.Scratch(r.Root)
	if err != nil {
		return "", err
	}

	// A throwaway index path unique to this call. The file is removed before
	// git sees it: git rejects an empty index file.
	f, err := os.CreateTemp(scratch, "snapshot-*.index")
	if err != nil {
		return "", fmt.Errorf("gitx: temp index: %w", err)
	}
	tmpIdx := f.Name()
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("gitx: temp index: %w", err)
	}
	defer os.Remove(tmpIdx)
	if err := os.Remove(tmpIdx); err != nil {
		return "", fmt.Errorf("gitx: temp index: %w", err)
	}

	// Seed from the real index so entry modes survive core.fileMode=false.
	realIdx, err := r.Git(ctx, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", err
	}
	if err := seedIndex(filepath.Clean(realIdx), tmpIdx); err != nil {
		return "", err
	}

	env := []string{"GIT_INDEX_FILE=" + tmpIdx}
	if _, err := r.Run(ctx, env, "add", "-A"); err != nil {
		return "", err
	}
	sha, err := r.Run(ctx, env, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(sha)), nil
}

// seedIndex copies realIdx to tmpIdx and preserves its modification time.
// Keeping the real index's mtime preserves git's racy-git check: entries
// modified in the same second/tick as the real index still compare racily
// clean against tmpIdx instead of being trusted against a newer copy time.
func seedIndex(realIdx, tmpIdx string) error {
	src, err := os.Open(realIdx)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("gitx: read index: %w", err)
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return fmt.Errorf("gitx: stat index: %w", err)
	}
	data, err := io.ReadAll(src)
	if err != nil {
		return fmt.Errorf("gitx: read index: %w", err)
	}
	if err := os.WriteFile(tmpIdx, data, 0o600); err != nil {
		return fmt.Errorf("gitx: seed temp index: %w", err)
	}
	mtime := info.ModTime()
	if err := os.Chtimes(tmpIdx, mtime, mtime); err != nil {
		return fmt.Errorf("gitx: preserve temp index mtime: %w", err)
	}
	return nil
}

// SnapshotCommand is `spindle snapshot`: it prints the tree SHA of the
// working tree.
func SnapshotCommand() cli.Command {
	return cli.Command{
		Name:    "snapshot",
		Summary: "print the tree SHA of the working tree, without committing",
		Run:     snapshotMain,
	}
}

func snapshotMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, "usage: spindle snapshot")
		return 2
	}
	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "spindle snapshot: %v\n", err)
		return 1
	}
	repo, err := Open(wd)
	if err != nil {
		fmt.Fprintf(stderr, "spindle snapshot: %v\n", err)
		return 1
	}
	sha, err := repo.Snapshot(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "spindle snapshot: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, sha)
	return 0
}
