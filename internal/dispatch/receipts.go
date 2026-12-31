package dispatch

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

const (
	maxTreeHashCacheEntries    = 256
	maxGateReceiptCacheEntries = 256
	maxGateReceiptDiskEntries  = 256

	receiptKindFull       = "full"
	receiptKindMilestones = "milestones"
)

// treeHashCache caches immutable commit SHA -> nonTaskTreeHash so idle passes
// and repeated receipt checks do not spawn git ls-tree repeatedly.
type treeHashCache struct {
	mu       sync.Mutex
	byCommit map[string]string
	order    []string
}

type gateReceipt struct {
	Kind       string                 `json:"kind"`
	Key        string                 `json:"key"`
	TreeHash   string                 `json:"tree_hash"`
	Result     gate.Result            `json:"result,omitempty"`
	Milestones []gate.MilestoneResult `json:"milestones,omitempty"`
	RecordedAt time.Time              `json:"recorded_at"`
}

// gateReceiptCache stores verified passing gate receipts in memory (bounded
// FIFO) backed by atomic 0600 JSON files under <r.dir>/gate-receipts/.
type gateReceiptCache struct {
	mu    sync.Mutex
	byKey map[string]gateReceipt
	order []string
}

// isFullHexSHA reports whether s is a 40-char (SHA-1) or 64-char (SHA-256)
// hex commit OID so symbolic refs like "HEAD" are never cached in memory.
func isFullHexSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// nonTaskTreeHash computes a deterministic SHA-256 over all git ls-tree -r
// entries of commit excluding trunk.TaskFile paths (docs/spindle/tasks/...,
// docs/spindle/closed/..., docs/spindle/closed.tsv).
func nonTaskTreeHash(ctx context.Context, gitRepo *gitx.Repo, commit string) (string, error) {
	if gitRepo == nil {
		return "", errors.New("nonTaskTreeHash: nil git repo")
	}
	commit = strings.TrimSpace(commit)
	if commit == "" || strings.HasPrefix(commit, "-") {
		return "", fmt.Errorf("nonTaskTreeHash: invalid commit %q", commit)
	}
	out, err := gitRepo.Run(ctx, []string{"LC_ALL=C"}, "ls-tree", "-r", "-z", "--full-tree", commit, "--")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			return "", fmt.Errorf("nonTaskTreeHash: unexpected ls-tree entry %q", entry)
		}
		if trunk.TaskFile(path) {
			continue
		}
		fmt.Fprintf(h, "%s\t%s\x00", meta, path)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// cachedNonTaskTreeHash returns nonTaskTreeHash for commit, caching immutable
// 40/64-char hex commit SHAs in memory.
func (r *Repo) cachedNonTaskTreeHash(ctx context.Context, gitRepo *gitx.Repo, commit string) (string, error) {
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return "", errors.New("cachedNonTaskTreeHash: empty commit")
	}
	cacheable := isFullHexSHA(commit)
	if cacheable && r != nil && r.treeHashCache != nil {
		r.treeHashCache.mu.Lock()
		if h, ok := r.treeHashCache.byCommit[commit]; ok {
			r.treeHashCache.mu.Unlock()
			return h, nil
		}
		r.treeHashCache.mu.Unlock()
	}
	h, err := nonTaskTreeHash(ctx, gitRepo, commit)
	if err != nil {
		return "", err
	}
	if cacheable && r != nil && r.treeHashCache != nil {
		r.treeHashCache.mu.Lock()
		if _, exists := r.treeHashCache.byCommit[commit]; !exists {
			if len(r.treeHashCache.order) >= maxTreeHashCacheEntries {
				evict := r.treeHashCache.order[0]
				r.treeHashCache.order = r.treeHashCache.order[1:]
				delete(r.treeHashCache.byCommit, evict)
			}
			r.treeHashCache.order = append(r.treeHashCache.order, commit)
		}
		r.treeHashCache.byCommit[commit] = h
		r.treeHashCache.mu.Unlock()
	}
	return h, nil
}

// isHarmlessReceiptEnv reports whether name is per-session/harness/shell
// metadata that does not affect build or test execution semantics.
func isHarmlessReceiptEnv(name string) bool {
	upper := strings.ToUpper(name)
	for _, prefix := range []string{"SPINDLE_", "CLAUDE", "AGY_", "ANTIGRAVITY_", "CODEX_"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	switch upper {
	case "PWD", "OLDPWD", "SHLVL", "_", "TERM_SESSION_ID", "WT_SESSION", "ITERM_SESSION_ID",
		"TERM", "COLORTERM", "TERM_PROGRAM", "TERM_PROGRAM_VERSION",
		"COLUMNS", "LINES", "NO_COLOR", "FORCE_COLOR", "CLICOLOR", "CLICOLOR_FORCE",
		"PAGER", "GIT_PAGER", "MANPAGER", "LESS", "LS_COLORS":
		return true
	}
	return false
}

func isPathEnvName(name string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(name, "PATH")
	}
	return name == "PATH"
}

func canonicalAgyBinDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(home, ".gemini", "antigravity-cli", "bin"))
}

func normalizeReceiptPath(val, agyBinDir string) string {
	if agyBinDir == "" || val == "" {
		return val
	}
	sep := string(os.PathListSeparator)
	parts := strings.Split(val, sep)
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			cleaned := filepath.Clean(p)
			if runtime.GOOS == "windows" {
				if strings.EqualFold(cleaned, agyBinDir) {
					continue
				}
			} else if cleaned == agyBinDir {
				continue
			}
		}
		kept = append(kept, p)
	}
	return strings.Join(kept, sep)
}

// receiptEnvHash computes a deterministic SHA-256 over the execution
// environment after stripping only harmless per-session/harness/shell/terminal
// metadata variables and the canonical Antigravity CLI internal bin dir from
// PATH, so any custom PATH/GOFLAGS/LD_PRELOAD/test-skipping override misses
// serve's environment automatically.
func receiptEnvHash(environ []string) string {
	agyBinDir := canonicalAgyBinDir()
	filtered := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, val, ok := strings.Cut(kv, "=")
		if !ok || name == "" || isHarmlessReceiptEnv(name) {
			continue
		}
		if isPathEnvName(name) && agyBinDir != "" {
			kv = name + "=" + normalizeReceiptPath(val, agyBinDir)
		}
		filtered = append(filtered, kv)
	}
	slices.Sort(filtered)
	h := sha256.New()
	for _, kv := range filtered {
		fmt.Fprintf(h, "%s\x00", kv)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// isWorktreeCleanForReceipt performs strict gate.changedFiles-grade cleanliness
// checks against expectedHead:
//   - disables hooks, fsmonitor, sparseCheckout, and ignoreStat,
//   - inspects porcelain v2 status including untracked, ignored, and submodules,
//     rejecting all dirty/untracked/ignored entries except .spindle/ under
//     ignored paths,
//   - verifies HEAD equals expectedHead,
//   - inspects `git ls-files -v -z` to reject assume-unchanged and skip-worktree.
func isWorktreeCleanForReceipt(ctx context.Context, dir, expectedHead string) bool {
	if strings.TrimSpace(dir) == "" || !isFullHexSHA(expectedHead) {
		return false
	}
	repo := &gitx.Repo{
		Root:   dir,
		Config: []string{"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.sparseCheckout=false", "core.ignoreStat=false"},
	}
	out, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"},
		"status", "--porcelain=v2", "--branch", "-z", "--no-renames",
		"--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return false
	}
	head := ""
	for _, row := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if row == "" {
			continue
		}
		kind, rest, _ := strings.Cut(row, " ")
		switch kind {
		case "#":
			if oid, ok := strings.CutPrefix(rest, "branch.oid "); ok {
				head = strings.TrimSpace(oid)
			}
		case "!":
			trimmed := strings.TrimSuffix(rest, "/")
			if trimmed == ".spindle" || strings.HasPrefix(rest, ".spindle/") {
				continue
			}
			return false
		default:
			// Any modified, added, deleted, unmerged, untracked, or unknown entry
			// makes the worktree non-clean for receipt generation.
			return false
		}
	}
	if head != expectedHead {
		return false
	}
	lsOut, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"}, "ls-files", "-v", "-z")
	if err != nil {
		return false
	}
	for _, row := range strings.Split(strings.TrimSuffix(string(lsOut), "\x00"), "\x00") {
		if len(row) < 2 {
			continue
		}
		tag := row[0]
		if tag == 'S' || (tag >= 'a' && tag <= 'z') {
			return false
		}
	}
	return true
}

func fullGateReceiptKey(treeHash, fullCmd, setup, envHash string) string {
	fullCmd = strings.TrimSpace(fullCmd)
	if treeHash == "" || fullCmd == "" || envHash == "" {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s", receiptKindFull, treeHash, fullCmd, strings.TrimSpace(setup), envHash)
	return hex.EncodeToString(h.Sum(nil))
}

func milestoneReceiptKey(treeHash, taskID string, accepts []task.Accept, trunkChecksTreeOID, setup string) string {
	if treeHash == "" || taskID == "" || len(accepts) == 0 {
		return ""
	}
	acceptJSON, err := json.Marshal(accepts)
	if err != nil {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%s",
		receiptKindMilestones, treeHash, taskID, string(acceptJSON), trunkChecksTreeOID, strings.TrimSpace(setup))
	return hex.EncodeToString(h.Sum(nil))
}

func allMilestonesPassed(results []gate.MilestoneResult) bool {
	if len(results) == 0 {
		return false
	}
	for _, mr := range results {
		if mr.Result.Outcome != gate.Passed {
			return false
		}
	}
	return true
}

func (r *Repo) gateReceiptDir() string {
	return filepath.Join(r.dir, "gate-receipts")
}

func (r *Repo) putGateReceiptLocked(key string, rec gateReceipt) {
	if _, exists := r.gateReceiptCache.byKey[key]; !exists {
		if len(r.gateReceiptCache.order) >= maxGateReceiptCacheEntries {
			evict := r.gateReceiptCache.order[0]
			r.gateReceiptCache.order = r.gateReceiptCache.order[1:]
			delete(r.gateReceiptCache.byKey, evict)
		}
		r.gateReceiptCache.order = append(r.gateReceiptCache.order, key)
	}
	r.gateReceiptCache.byKey[key] = rec
}

func (r *Repo) loadGateReceipt(key, expectedKind string) (gateReceipt, bool) {
	if r == nil || key == "" {
		return gateReceipt{}, false
	}
	valid := func(rec gateReceipt) bool {
		if rec.Key != key || rec.Kind != expectedKind {
			return false
		}
		switch expectedKind {
		case receiptKindFull:
			return rec.Result.Outcome == gate.Passed
		case receiptKindMilestones:
			return allMilestonesPassed(rec.Milestones)
		default:
			return false
		}
	}
	if r.gateReceiptCache != nil {
		r.gateReceiptCache.mu.Lock()
		rec, ok := r.gateReceiptCache.byKey[key]
		r.gateReceiptCache.mu.Unlock()
		if ok && valid(rec) {
			return rec, true
		}
	}
	if r.dir == "" {
		return gateReceipt{}, false
	}
	data, err := os.ReadFile(filepath.Join(r.gateReceiptDir(), key+".json"))
	if err != nil {
		return gateReceipt{}, false
	}
	var rec gateReceipt
	if err := json.Unmarshal(data, &rec); err != nil || !valid(rec) {
		return gateReceipt{}, false
	}
	if r.gateReceiptCache != nil {
		r.gateReceiptCache.mu.Lock()
		r.putGateReceiptLocked(key, rec)
		r.gateReceiptCache.mu.Unlock()
	}
	return rec, true
}

func (r *Repo) saveGateReceipt(rec gateReceipt) {
	if r == nil || rec.Key == "" {
		return
	}
	if rec.RecordedAt.IsZero() && r.Now != nil {
		rec.RecordedAt = r.Now()
	}
	if r.gateReceiptCache != nil {
		r.gateReceiptCache.mu.Lock()
		r.putGateReceiptLocked(rec.Key, rec)
		r.gateReceiptCache.mu.Unlock()
	}
	if r.dir == "" {
		return
	}
	dir := r.gateReceiptDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}
	if err := atomicfile.Write(dir, rec.Key+".json", data, 0o600); err != nil {
		return
	}
	r.pruneGateReceiptsDisk(dir)
}

func (r *Repo) pruneGateReceiptsDisk(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type fileStamp struct {
		name string
		mod  time.Time
	}
	var files []fileStamp
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fileStamp{name: e.Name(), mod: info.ModTime()})
	}
	if len(files) <= maxGateReceiptDiskEntries {
		return
	}
	slices.SortFunc(files, func(a, b fileStamp) int {
		if !a.mod.Equal(b.mod) {
			if a.mod.Before(b.mod) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.name, b.name)
	})
	excess := len(files) - maxGateReceiptDiskEntries
	for _, f := range files[:excess] {
		_ = os.Remove(filepath.Join(dir, f.name))
	}
}

func (r *Repo) lookupFullGateReceipt(key string) (gate.Result, bool) {
	rec, ok := r.loadGateReceipt(key, receiptKindFull)
	if !ok {
		return gate.Result{}, false
	}
	return rec.Result, true
}

func (r *Repo) saveFullGateReceipt(key, treeHash string, res gate.Result) {
	if key == "" || res.Outcome != gate.Passed {
		return
	}
	r.saveGateReceipt(gateReceipt{
		Kind:     receiptKindFull,
		Key:      key,
		TreeHash: treeHash,
		Result:   res,
	})
}

func (r *Repo) hasFullGateReceipt(ctx context.Context, gitRepo *gitx.Repo, commit, fullCmd, setup string) bool {
	fullCmd = strings.TrimSpace(fullCmd)
	if fullCmd == "" {
		return true
	}
	treeHash, err := r.cachedNonTaskTreeHash(ctx, gitRepo, commit)
	if err != nil || treeHash == "" {
		return false
	}
	key := fullGateReceiptKey(treeHash, fullCmd, setup, receiptEnvHash(os.Environ()))
	_, ok := r.lookupFullGateReceipt(key)
	return ok
}

func (r *Repo) lookupMilestoneReceipt(key string) ([]gate.MilestoneResult, bool) {
	rec, ok := r.loadGateReceipt(key, receiptKindMilestones)
	if !ok {
		return nil, false
	}
	return slices.Clone(rec.Milestones), true
}

func (r *Repo) saveMilestoneReceipt(key, treeHash string, results []gate.MilestoneResult) {
	if key == "" || !allMilestonesPassed(results) {
		return
	}
	r.saveGateReceipt(gateReceipt{
		Kind:       receiptKindMilestones,
		Key:        key,
		TreeHash:   treeHash,
		Milestones: slices.Clone(results),
	})
}
