package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/session"
)

// minVersion is the version with which every rule of this package was
// observed. Claude Code updates itself, so a later one is accepted as long as
// its session list keeps the known form.
var minVersion = []int{2, 1, 358}

var version = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)`)

// Preflight implements session.Harness.
func (h *harness) Preflight(ctx context.Context, dir string) error {
	out, _, err := h.run(ctx, "", "--version")
	if err != nil {
		return err
	}
	m := version.FindStringSubmatch(out)
	if m == nil {
		return fmt.Errorf("claude --version printed no version: %s", oneLine(out))
	}
	var got []int
	for _, part := range m[1:] {
		n, err := strconv.Atoi(part)
		if err != nil {
			return fmt.Errorf("claude --version printed %s: %w", m[0], err)
		}
		got = append(got, n)
	}
	if slices.Compare(got, minVersion) < 0 {
		return &session.SetupError{
			Reason: fmt.Sprintf("Claude Code %s is too old, spindle needs %d.%d.%d", m[0], minVersion[0], minVersion[1], minVersion[2]),
			Fix:    "run claude update",
		}
	}
	if _, err := h.list(ctx); err != nil {
		return err
	}
	root := mainCheckout(ctx, dir)
	if err := ctx.Err(); err != nil {
		return err
	}
	return trusted(dir, root)
}

// trusted tells whether Claude Code has a trust record that covers the folder.
// It keeps one for the main checkout, which covers the linked worktrees. By
// the text of the program, one of a parent folder counts too, but not one of the
// home folder, which is trusted for one session at a time. Neither was tried.
// A parent is accepted, because Claude Code would show no trust prompt there,
// and the fix of the refusal would lead nowhere.
//
// A record that cannot be read refuses nothing, because Start is refused where
// the trust is missing.
func trusted(dir, root string) error {
	file, err := configFile()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	config := struct {
		Projects map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}{}
	if err == nil && json.Unmarshal(data, &config) != nil {
		return nil
	}
	home, err := os.UserHomeDir()
	if err == nil {
		home = resolve(home)
	}
	for _, from := range []string{root, resolve(dir)} {
		for at := from; ; at = filepath.Dir(at) {
			if at != home && config.Projects[at].Trusted {
				return nil
			}
			if at == filepath.Dir(at) {
				break
			}
		}
	}
	return untrusted(root)
}

// configFile is where Claude Code keeps the trust records.
func configFile() (string, error) {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = home
	}
	return filepath.Join(dir, ".claude.json"), nil
}

// untrusted is the refusal for a main checkout. The one of Claude Code names
// the linked worktree instead.
func untrusted(root string) error {
	fix := fmt.Sprintf("run claude once in %s and accept the trust prompt", root)
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		fix += ", with CLAUDE_CONFIG_DIR=" + dir
	}
	return &session.SetupError{Reason: "Claude Code does not trust the folder " + root, Fix: fix}
}

// mainCheckout returns the main checkout of the repository of dir, or dir
// outside a repository.
func mainCheckout(ctx context.Context, dir string) string {
	out, err := (&gitx.Repo{Root: dir}).Git(ctx, "worktree", "list", "--porcelain")
	first, _, _ := strings.Cut(out, "\n")
	if root, ok := strings.CutPrefix(first, "worktree "); err == nil && ok {
		return filepath.FromSlash(root)
	}
	return resolve(dir)
}

// resolve follows the links in a path, if it can.
func resolve(dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return filepath.Clean(dir)
}
