package dispatch

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/workspace"
)

// The files under .spindle/ in the worktree of a task. Serve writes the first
// two, and the commands and hooks of the session write the others.
const (
	attemptFile = "attempt.json"
	taskCopy    = "task" // a folder with task.toml and spec.md as they are on trunk
	claimFile   = "claim.json"
	seenFile    = "seen.jsonl"
	waitingFile = "waiting.json"
)

// attempt is the content of attempt.json. It tells the commands and hooks of a
// session which attempt it belongs to.
type attempt struct {
	Task    string `json:"task"`
	Attempt int    `json:"attempt"`
	Harness string `json:"harness"`
	Role    string `json:"role"`
	Nonce   string `json:"nonce"`
	// Session is empty until the harness has reported it.
	Session string `json:"session,omitempty"`
}

const roleBuilder = "builder"

// claimKind tells the two claims of a builder apart.
type claimKind string

// The kinds of claims.
const (
	finishes claimKind = "finish"
	blocks   claimKind = "block"
)

// claim is the content of claim.json.
type claim struct {
	lifecycle.Claim
	Kind claimKind `json:"kind"`
	// Text is the reason or question of a block.
	Text string `json:"text,omitempty"`
	// Report is the report file of a finish, as the agent wrote it.
	Report string    `json:"report,omitempty"`
	At     time.Time `json:"at"`
}

// proof is one line of seen.jsonl.
type proof struct {
	lifecycle.Proof
	Source string    `json:"source,omitempty"`
	At     time.Time `json:"at"`
}

// waiting is the content of waiting.json: the turn has ended, but these commands
// still run.
type waiting struct {
	Nonce      string   `json:"nonce"`
	Background []string `json:"background"`
}

func inWorkspace(worktree string, name ...string) string {
	return filepath.Join(append([]string{worktree, workspace.Dir}, name...)...)
}

// readFile reads one JSON file under .spindle/. ok is false when it is missing.
func readFile[T any](worktree, name string) (v T, ok bool, err error) {
	path := inWorkspace(worktree, name)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return v, false, fmt.Errorf("%s: %w", path, err)
	}
	return v, true, nil
}

// damaged reports whether readFile found a file that is no JSON of its kind.
func damaged(err error) bool {
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	return errors.As(err, &syntax) || errors.As(err, &kind)
}

// readClaim returns the claim in a worktree. A damaged or malformed one can
// only be the work of an agent, and counts as none, or the task would wait for
// it forever.
func readClaim(worktree string) (c claim, ok bool, err error) {
	c, ok, err = readFile[claim](worktree, claimFile)
	if damaged(err) {
		return claim{}, false, nil
	}
	if err != nil || !ok {
		return claim{}, false, err
	}
	if c.ID == "" || (c.Kind != finishes && (c.Kind != blocks || strings.TrimSpace(c.Text) == "")) {
		return claim{}, false, nil
	}
	return c, true, nil
}

func writeFile(worktree, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(inWorkspace(worktree), name, append(data, '\n'), 0o644)
}

// appendProof adds a line. Several sessions may write at the same moment, and
// one short write keeps the lines whole. A prior line cut off by a crash is
// ended with a newline first so it spoils no later proof.
func appendProof(worktree string, p proof) error {
	line, err := json.Marshal(p)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(inWorkspace(worktree, seenFile), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if end, seekErr := f.Seek(0, io.SeekEnd); seekErr == nil && end > 0 {
		var last [1]byte
		if _, readErr := f.ReadAt(last[:], end-1); readErr == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Close())
}

// readProofs returns the hook proofs with the given nonce. A line that was cut
// off by a crash is no proof.
func readProofs(worktree, nonce string) ([]lifecycle.Proof, error) {
	data, err := os.ReadFile(inWorkspace(worktree, seenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []lifecycle.Proof
	for line := range bytes.Lines(data) {
		var p proof
		if json.Unmarshal(line, &p) == nil && p.Nonce == nonce && nonce != "" {
			out = append(out, p.Proof)
		}
	}
	return out, nil
}

// readAllProofSessions returns every distinct non-empty session ID recorded in
// seen.jsonl regardless of nonce, skipping corrupt or truncated lines.
func readAllProofSessions(worktree string) ([]string, error) {
	data, err := os.ReadFile(inWorkspace(worktree, seenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for line := range bytes.Lines(data) {
		var p proof
		if json.Unmarshal(line, &p) == nil && p.Session != "" && !slices.Contains(out, p.Session) {
			out = append(out, p.Session)
		}
	}
	return out, nil
}

// gitTree is one entry of git worktree list.
type gitTree struct {
	dir, head, branch string
	// initializing marks one whose creation was interrupted, or goes on.
	initializing bool
}

const (
	worktreeListTries = 5
	worktreeRetryBase = 20 * time.Millisecond
	worktreeRetryMax  = 160 * time.Millisecond
)

func hasWorktreeMeta(msg string) bool {
	return strings.Contains(msg, ".git/worktrees") || strings.Contains(msg, `.git\worktrees`)
}

// isTransientWorktreeListErr reports whether err is a transient git 2.43
// concurrency race from a concurrent worktree add/remove or ref lock while
// listing worktrees. Permanent errors (missing repo, permission denied, bad
// arguments) return false so they fail immediately.
func isTransientWorktreeListErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	// Git 2.43 creates/removes .git/worktrees/<name>/ non-atomically (mkdir
	// then gitdir/commondir/HEAD, or unlinking files before rmdir).
	if strings.Contains(msg, "failed to read") &&
		(strings.Contains(msg, "commondir") || hasWorktreeMeta(msg)) &&
		(strings.Contains(msg, "No such file or directory") || strings.Contains(msg, ": Success")) {
		return true
	}
	if strings.Contains(msg, "Invalid path") &&
		hasWorktreeMeta(msg) &&
		strings.Contains(msg, "No such file or directory") {
		return true
	}
	if strings.Contains(msg, "could not create directory of") &&
		hasWorktreeMeta(msg) &&
		strings.Contains(msg, "No such file or directory") {
		return true
	}
	if strings.Contains(msg, "bad object worktrees/") {
		return true
	}
	if strings.Contains(msg, "cannot lock ref") && strings.Contains(msg, ".lock") &&
		(strings.Contains(msg, "File exists") || strings.Contains(msg, "No such file or directory")) {
		return true
	}
	if strings.Contains(msg, "Unable to create") && strings.Contains(msg, ".lock") && strings.Contains(msg, "File exists") {
		return true
	}
	return false
}

func worktreeRetryWait(ctx context.Context, try int) error {
	shift := min(max(try-1, 0), 10)
	wait := worktreeRetryBase << shift
	if wait <= 0 || wait > worktreeRetryMax {
		wait = worktreeRetryMax
	}
	minWait := wait - wait/4
	span := wait / 2
	delay := min(minWait+rand.N(span+1), worktreeRetryMax)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// listWorktrees returns the main checkout first.
func listWorktrees(ctx context.Context, repo *gitx.Repo) ([]gitTree, error) {
	var out []byte
	var err error
	for try := 1; ; try++ {
		out, err = repo.Run(ctx, []string{"LC_ALL=C"}, "worktree", "list", "--porcelain", "-z")
		if err == nil {
			break
		}
		if ctx.Err() != nil || !isTransientWorktreeListErr(err) || try >= worktreeListTries {
			return nil, err
		}
		if waitErr := worktreeRetryWait(ctx, try); waitErr != nil {
			return nil, waitErr
		}
	}
	var trees []gitTree
	for _, word := range strings.Split(string(out), "\x00") {
		key, value, _ := strings.Cut(word, " ")
		if key == "worktree" {
			trees = append(trees, gitTree{dir: value})
		}
		if len(trees) == 0 {
			continue
		}
		t := &trees[len(trees)-1]
		switch key {
		case "HEAD":
			t.head = value
		case "branch":
			t.branch = strings.TrimPrefix(value, "refs/heads/")
		case "locked":
			t.initializing = value == "initializing"
		}
	}
	if len(trees) == 0 {
		return nil, fmt.Errorf("git worktree list printed no worktree: %q", out)
	}
	return trees, nil
}

func findTree(trees []gitTree, dir string) (gitTree, bool) {
	for _, t := range trees {
		if samePath(t.dir, dir) {
			return t, true
		}
	}
	return gitTree{}, false
}

// samePath compares two spellings of a folder, which may be missing.
func samePath(a, b string) bool { return realPath(a) == realPath(b) }

func realPath(p string) string {
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	if parent := filepath.Dir(p); parent != p {
		return filepath.Join(realPath(parent), filepath.Base(p))
	}
	return p
}

// pathWithin reports whether child equals parent or lies inside it.
func pathWithin(child, parent string) bool {
	if child == "" || parent == "" {
		return false
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// worktreeDir is the parent folder of the task worktrees.
func (r *Repo) worktreeDir(c Control) string {
	folder := cmp.Or(filepath.FromSlash(c.Worktrees), filepath.Join("..", filepath.Base(r.main)+".spindle"))
	if !filepath.IsAbs(folder) {
		folder = filepath.Join(r.main, folder)
	}
	return folder
}

// worktreeOf is the place for the worktree of a task that has none yet.
func (r *Repo) worktreeOf(c Control, id string) string {
	return filepath.Join(r.worktreeDir(c), id)
}

// tree is what git status says about a worktree.
type tree struct {
	head, branch string // branch is empty when HEAD is on none
	// changed lists the files that differ from HEAD or are not tracked.
	changed []string
}

func status(ctx context.Context, worktree string) (tree, error) {
	// Without optional locks, git does not get into the way of the agent.
	out, err := (&gitx.Repo{Root: worktree}).Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0"},
		"-c", "core.fsmonitor=false", "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return tree{}, err
	}
	var t tree
	words := strings.Split(string(out), "\x00")
	for i := 0; i < len(words); i++ {
		word := words[i]
		// The number of columns before the path depends on the kind of the entry.
		columns := map[byte]int{'1': 8, '2': 9, 'u': 10, '?': 1}
		switch {
		case word == "":
		case strings.HasPrefix(word, "# branch.oid "):
			t.head = strings.TrimPrefix(word, "# branch.oid ")
		case strings.HasPrefix(word, "# branch.head "):
			if t.branch = strings.TrimPrefix(word, "# branch.head "); t.branch == "(detached)" {
				t.branch = ""
			}
		case word[0] == '#':
		default:
			n, ok := columns[word[0]]
			col := strings.SplitN(word, " ", n+1)
			if !ok || len(col) != n+1 {
				return tree{}, fmt.Errorf("unexpected row of git status: %q", word)
			}
			t.changed = append(t.changed, col[n])
			if word[0] == '2' {
				i++ // the old name of a renamed file follows
			}
		}
	}
	return t, nil
}

// newestChange returns when the latest of the changed files was written. A file
// that was deleted counts with its folder.
func newestChange(ctx context.Context, worktree string) (time.Time, error) {
	t, err := status(ctx, worktree)
	if err != nil {
		return time.Time{}, err
	}
	var newest time.Time
	for _, name := range t.changed {
		path := filepath.Join(worktree, filepath.FromSlash(name))
		for !exists(path) && len(path) > len(worktree) {
			path = filepath.Dir(path)
		}
		if info, err := os.Lstat(path); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest, nil
}

// isAncestor reports whether the commit is reachable from the other one.
func isAncestor(ctx context.Context, repo *gitx.Repo, commit, of string) (bool, error) {
	out, err := repo.Git(ctx, "rev-list", "--max-count=1", commit, "^"+of)
	return err == nil && out == "", err
}
