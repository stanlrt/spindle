// Package workspace is the single source of .spindle paths.
package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/model"
)

const (
	// Dir is the workspace directory name, created at the checkout root.
	Dir = ".spindle"
	// CurrentFile holds the active run id, one line.
	CurrentFile = "current"
)

// Artifacts configures where plan-mode spec and plan files are written.
// Mode is "commit" (written under Dir in the repo) or "local" (kept in the
// workspace only).
type Artifacts struct {
	Mode string
	Dir  string
}

// Ensure creates <root>/.spindle, writes its self-ignoring .gitignore and
// returns the absolute directory.
func Ensure(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("workspace: resolve %s: %w", root, err)
	}
	dir := filepath.Join(abs, Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("workspace: create %s: %w", dir, err)
	}
	if err := ensureGitignore(dir); err != nil {
		return "", err
	}
	return dir, nil
}

const gitignoreBody = "*\n"

// ensureGitignore writes the self-ignoring .gitignore only when it is missing
// or different, so a call in the steady state writes nothing. A write goes to
// a temp file that is renamed over the target, so a reader never sees a
// half-written file.
func ensureGitignore(dir string) error {
	path := filepath.Join(dir, ".gitignore")
	if b, err := os.ReadFile(path); err == nil && string(b) == gitignoreBody {
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".gitignore.tmp-*")
	if err != nil {
		return fmt.Errorf("workspace: write .gitignore: %w", err)
	}
	name := tmp.Name()
	_, werr := tmp.WriteString(gitignoreBody)
	cerr := tmp.Chmod(0o644)
	if err := errors.Join(werr, cerr, tmp.Close()); err != nil {
		os.Remove(name)
		return fmt.Errorf("workspace: write .gitignore: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return fmt.Errorf("workspace: write .gitignore: %w", err)
	}
	return nil
}

// Scratch ensures the workspace and returns <root>/.spindle/scratch/,
// creating it.
func Scratch(root string) (string, error) {
	dir, err := Ensure(root)
	if err != nil {
		return "", err
	}
	scratch := filepath.Join(dir, "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return "", fmt.Errorf("workspace: create scratch: %w", err)
	}
	return scratch, nil
}

// StatusFile returns <root>/.spindle/status.json. It creates nothing.
func StatusFile(root string) string {
	return filepath.Join(root, Dir, "status.json")
}

// QuestionLog returns the questions.jsonl path in the scratch directory,
// creating the scratch directory on demand.
func QuestionLog(root string) (string, error) {
	scratch, err := Scratch(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(scratch, "questions.jsonl"), nil
}

// CurrentRunDir reads .spindle/current and returns the run directory
// .spindle/runs/<id>/. ok is false when there is no current file.
func CurrentRunDir(root string) (dir string, ok bool, err error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", false, fmt.Errorf("workspace: resolve %s: %w", root, err)
	}
	b, err := os.ReadFile(filepath.Join(abs, Dir, CurrentFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("workspace: read current: %w", err)
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", false, fmt.Errorf("workspace: %s is empty", filepath.Join(Dir, CurrentFile))
	}
	if id == "." || id == ".." || filepath.Base(id) != id {
		return "", false, fmt.Errorf("workspace: %s holds %q, not a run id", filepath.Join(Dir, CurrentFile), id)
	}
	return filepath.Join(abs, Dir, "runs", id), true, nil
}

// mainCheckout returns the main checkout of the repository containing root:
// its own top level, or from a linked worktree the first entry of
// `git worktree list`, which is the same from every linked worktree. For a bare
// repository with linked worktrees it is the common git dir, so the workspace
// is per repository. It errors when root itself is a bare repository.
func mainCheckout(root string) (string, error) {
	bare, err := gitOut(root, "rev-parse", "--is-bare-repository")
	if err != nil {
		return "", err
	}
	if bare == "true" {
		return "", fmt.Errorf("workspace: %s is a bare repository; no main checkout", root)
	}
	gitDir, err := gitOut(root, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return "", err
	}
	common, err := gitOut(root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if gitDir == common {
		// Not a linked worktree: its own top level is the main checkout (for a
		// submodule `git worktree list` names the directory inside .git).
		return gitOut(root, "rev-parse", "--show-toplevel")
	}
	list, err := gitOut(root, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	// The first entry is the main work tree; for a bare repository it is the
	// bare directory itself, which is the per-repository location.
	first, _, _ := strings.Cut(list, "\n")
	path, ok := strings.CutPrefix(first, "worktree ")
	if !ok || path == "" {
		return "", fmt.Errorf("workspace: unexpected git worktree list output %q", first)
	}
	return path, nil
}

// HistoryPath returns the history directory path of the main checkout,
// which survives worktree removal: <main>/.spindle/history/. It creates
// nothing and the directory may not exist.
func HistoryPath(root string) (string, error) {
	main, err := mainCheckout(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(main, Dir, "history"), nil
}

// HistoryDir returns HistoryPath(root), creating the workspace and the
// history directory on demand.
func HistoryDir(root string) (string, error) {
	main, err := mainCheckout(root)
	if err != nil {
		return "", err
	}
	if _, err := Ensure(main); err != nil {
		return "", err
	}
	hist := filepath.Join(main, Dir, "history")
	if err := os.MkdirAll(hist, 0o755); err != nil {
		return "", fmt.Errorf("workspace: create history: %w", err)
	}
	return hist, nil
}

func gitOut(root string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("workspace: git %s: %w: %s", args[0], err, strings.Join(strings.Fields(stderr.String()), " "))
	}
	return strings.TrimSpace(string(out)), nil
}

// ArtifactDir creates and returns a new artifact directory named
// <YYYY-MM-DD>-<type>-<slug> (day in UTC). A name that already exists gets
// the suffix -2, -3, ... (first free). Commit mode uses <root>/<a.Dir>, so
// a linked worktree writes into its own tree. Local mode uses
// <main checkout>/.spindle/artifacts, so every worktree shares one copy.
func ArtifactDir(root string, a Artifacts, day time.Time, typ model.ChangeType, slug string) (string, error) {
	if !typ.Valid() {
		return "", fmt.Errorf("workspace: invalid change type %q", typ)
	}
	if !model.ValidSlug(slug) {
		return "", fmt.Errorf("workspace: invalid slug %q (kebab-case, at most 5 words)", slug)
	}
	base, err := ArtifactBase(root, a)
	if err != nil {
		return "", err
	}
	if a.Mode == "local" {
		mainDir, err := mainCheckout(root)
		if err != nil {
			return "", err
		}
		if _, err := Ensure(mainDir); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("workspace: create artifacts dir: %w", err)
	}

	stem := day.UTC().Format("2006-01-02") + "-" + string(typ) + "-" + slug
	// os.Mkdir is atomic, so two runs cannot both claim the same name.
	for n := 1; ; n++ {
		name := stem
		if n > 1 {
			name = fmt.Sprintf("%s-%d", stem, n)
		}
		dir := filepath.Join(base, name)
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("workspace: create artifact dir: %w", err)
		}
	}
}

// ArtifactBase returns the directory artifact directories are created in,
// creating nothing: <root>/<a.Dir> in commit mode, and
// <main checkout>/.spindle/artifacts in local mode, shared by every worktree.
func ArtifactBase(root string, a Artifacts) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("workspace: resolve %s: %w", root, err)
	}
	switch a.Mode {
	case "commit":
		if a.Dir == "" {
			return "", errors.New("workspace: commit-mode artifacts need a dir")
		}
		return filepath.Join(abs, a.Dir), nil
	case "local":
		mainDir, err := mainCheckout(abs)
		if err != nil {
			return "", err
		}
		return filepath.Join(mainDir, Dir, "artifacts"), nil
	default:
		return "", fmt.Errorf("workspace: artifacts mode must be commit or local, got %q", a.Mode)
	}
}
