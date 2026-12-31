package trunk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// DiffStat is one non-closing changed file between a base commit and a
// candidate commit, with its raw mode/blob identity and added/deleted lines.
// When PatchHash is non-empty (and Binary is false), HashDiffStats hashes
// PatchHash and modes instead of raw OldBlob/NewBlob.
type DiffStat struct {
	Path      string
	OldMode   string
	NewMode   string
	OldBlob   string
	NewBlob   string
	PatchHash string
	Added     int
	Deleted   int
	Binary    bool
}

// isClosingPath reports whether path belongs to the closing edit of taskID
// (deleting docs/spindle/tasks/<id>/... or adding docs/spindle/closed/<id>.tsv).
func isClosingPath(taskID, p string) bool {
	if taskID == "" {
		return false
	}
	if p == "docs/spindle/closed/"+taskID+".tsv" {
		return true
	}
	prefix := tasksDir + "/" + taskID + "/"
	return p == tasksDir+"/"+taskID || strings.HasPrefix(p, prefix)
}

// ReviewKey computes the whitespace-sensitive raw diff key between base and
// candidate, excluding the closing edit of taskID. For each changed path, the
// key hashes the before/after file mode and blob OID. It stays identical when
// trunk changes unrelated files, and changes whenever a file of the patch
// changes (including whitespace-only edits) or trunk modifies a file of the
// patch. It also returns per-file diff statistics for sharding and fast-path
// checks.
func (t *Trunk) ReviewKey(ctx context.Context, base, candidate, taskID string) (string, []DiffStat, error) {
	return t.ReviewKeyWithPatchHash(ctx, base, candidate, taskID, nil)
}

// ReviewKeyWithPatchHash computes the review key between base and candidate,
// excluding the closing edit of taskID. For any non-binary changed path where
// usePatchHash != nil && usePatchHash(path) is true, it hashes the file's
// modes, path, and whitespace-sensitive unified diff hunk lines (dropping only
// volatile blob hashes and hunk line-number offsets) into DiffStat.PatchHash
// instead of hashing raw OldBlob/NewBlob. All other files hash strict
// OldMode + NewMode + OldBlob + NewBlob + Path.
func (t *Trunk) ReviewKeyWithPatchHash(ctx context.Context, base, candidate, taskID string, usePatchHash func(path string) bool) (string, []DiffStat, error) {
	rawOut, err := t.repo.Run(ctx, nil, "diff-tree", "-r", "--no-renames", "--raw", "-z", base, candidate)
	if err != nil {
		return "", nil, fmt.Errorf("trunk: diff-tree --raw: %w", err)
	}
	rawEntries, err := parseRawDiff(string(rawOut), taskID)
	if err != nil {
		return "", nil, err
	}
	numOut, err := t.repo.Run(ctx, nil, "diff-tree", "-r", "--no-renames", "--numstat", "-z", base, candidate)
	if err != nil {
		return "", nil, fmt.Errorf("trunk: diff-tree --numstat: %w", err)
	}
	numStats := parseNumstat(string(numOut))

	slices.SortFunc(rawEntries, func(a, b DiffStat) int {
		return strings.Compare(a.Path, b.Path)
	})
	var qualifying []int
	for i := range rawEntries {
		e := &rawEntries[i]
		if ns, ok := numStats[e.Path]; ok {
			e.Added, e.Deleted, e.Binary = ns.added, ns.deleted, ns.binary
		}
		if usePatchHash != nil && !e.Binary && usePatchHash(e.Path) {
			qualifying = append(qualifying, i)
		}
	}
	if len(qualifying) > 0 {
		if err := t.computePatchHashes(ctx, base, candidate, rawEntries, qualifying); err != nil {
			return "", nil, err
		}
	}
	return HashDiffStats(rawEntries), rawEntries, nil
}

// computePatchHashes computes whitespace-sensitive hunk hashes for entries at
// qualifying indices in one batched git diff call (falling back to single-path
// calls only for paths with characters git quotes even under quotePath=false).
func (t *Trunk) computePatchHashes(ctx context.Context, base, candidate string, entries []DiffStat, qualifying []int) error {
	var batchIdx, singleIdx []int
	for _, idx := range qualifying {
		if needsSingleDiff(entries[idx].Path) {
			singleIdx = append(singleIdx, idx)
		} else {
			batchIdx = append(batchIdx, idx)
		}
	}
	if len(batchIdx) > 0 {
		args := []string{
			"-c", "core.quotePath=false",
			"diff", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color",
			"--src-prefix=a/", "--dst-prefix=b/", "--inter-hunk-context=0", "-U0",
			base, candidate, "--",
		}
		headerToIdx := make(map[string]int, len(batchIdx))
		for _, idx := range batchIdx {
			p := entries[idx].Path
			args = append(args, ":(literal)"+p)
			headerToIdx["diff --git a/"+p+" b/"+p] = idx
		}
		out, err := t.repo.Run(ctx, nil, args...)
		if err != nil {
			return fmt.Errorf("trunk: diff -U0 patch hash: %w", err)
		}
		parsed, seen := parseBatchPatchTokens(string(out), headerToIdx)
		for _, idx := range batchIdx {
			if !seen[idx] {
				// Fallback if git formatted the header unexpectedly.
				singleIdx = append(singleIdx, idx)
				continue
			}
			sec := parsed[idx]
			if sec.binary {
				continue
			}
			e := &entries[idx]
			e.PatchHash = hashPatchTokens(e.OldMode, e.NewMode, e.Path, sec.tokens)
		}
	}
	for _, idx := range singleIdx {
		e := &entries[idx]
		out, err := t.repo.Run(ctx, nil,
			"-c", "core.quotePath=false",
			"diff", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color",
			"--src-prefix=a/", "--dst-prefix=b/", "--inter-hunk-context=0", "-U0",
			base, candidate, "--", ":(literal)"+e.Path,
		)
		if err != nil {
			return fmt.Errorf("trunk: diff -U0 patch hash (%s): %w", e.Path, err)
		}
		sec := parseSinglePatchTokens(string(out))
		if sec.binary {
			continue
		}
		e.PatchHash = hashPatchTokens(e.OldMode, e.NewMode, e.Path, sec.tokens)
	}
	return nil
}

func needsSingleDiff(path string) bool {
	for i := 0; i < len(path); i++ {
		b := path[i]
		if b < 0x20 || b == 0x7f || b == '"' || b == '\\' {
			return true
		}
	}
	return false
}

type patchSection struct {
	tokens []string
	binary bool
}

func parseBatchPatchTokens(out string, headerToIdx map[string]int) (map[int]patchSection, map[int]bool) {
	parsed := make(map[int]patchSection, len(headerToIdx))
	seen := make(map[int]bool, len(headerToIdx))
	curIdx := -1
	inHunk := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			if idx, ok := headerToIdx[line]; ok {
				curIdx = idx
				seen[idx] = true
				inHunk = false
			} else {
				curIdx = -1
				inHunk = false
			}
			continue
		}
		if curIdx < 0 {
			continue
		}
		sec := parsed[curIdx]
		if !inHunk {
			if strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch" {
				sec.binary = true
				parsed[curIdx] = sec
				continue
			}
			if strings.HasPrefix(line, "@@ ") {
				inHunk = true
				sec.tokens = append(sec.tokens, "@@")
				parsed[curIdx] = sec
			}
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			sec.tokens = append(sec.tokens, "@@")
			parsed[curIdx] = sec
		} else if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, `\ `) {
			sec.tokens = append(sec.tokens, line)
			parsed[curIdx] = sec
		}
	}
	return parsed, seen
}

func parseSinglePatchTokens(out string) patchSection {
	var sec patchSection
	inHunk := false
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			inHunk = false
			continue
		}
		if !inHunk {
			if strings.HasPrefix(line, "Binary files ") || line == "GIT binary patch" {
				sec.binary = true
				return sec
			}
			if strings.HasPrefix(line, "@@ ") {
				inHunk = true
				sec.tokens = append(sec.tokens, "@@")
			}
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			sec.tokens = append(sec.tokens, "@@")
		} else if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, `\ `) {
			sec.tokens = append(sec.tokens, line)
		}
	}
	return sec
}

func hashPatchTokens(oldMode, newMode, path string, tokens []string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00", oldMode, newMode, path)
	for _, tok := range tokens {
		h.Write([]byte(tok))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// HashDiffStats computes the deterministic SHA-256 review key over a slice of
// DiffStat entries (identical to ReviewKey / ReviewKeyWithPatchHash when given
// all non-closing entries).
func HashDiffStats(stats []DiffStat) string {
	sorted := slices.Clone(stats)
	slices.SortFunc(sorted, func(a, b DiffStat) int {
		return strings.Compare(a.Path, b.Path)
	})
	h := sha256.New()
	for _, e := range sorted {
		if e.PatchHash != "" && !e.Binary {
			fmt.Fprintf(h, "patch\x00%s\x00%s\x00%s\x00%s\x00", e.OldMode, e.NewMode, e.PatchHash, e.Path)
		} else {
			fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00", e.OldMode, e.NewMode, e.OldBlob, e.NewBlob, e.Path)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// parseRawDiff parses `git diff-tree -r --no-renames --raw -z` output.
// Format: ":<oldMode> <newMode> <oldBlob> <newBlob> <status>\x00<path>\x00..."
func parseRawDiff(out, taskID string) ([]DiffStat, error) {
	var stats []DiffStat
	parts := strings.Split(out, "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		meta := parts[i]
		if meta == "" {
			continue
		}
		path := parts[i+1]
		if !strings.HasPrefix(meta, ":") {
			return nil, fmt.Errorf("trunk: unexpected raw diff entry %q", meta)
		}
		fields := strings.Fields(meta[1:])
		if len(fields) < 5 {
			return nil, fmt.Errorf("trunk: unexpected raw diff fields %q", meta)
		}
		if isClosingPath(taskID, path) {
			continue
		}
		stats = append(stats, DiffStat{
			Path:    path,
			OldMode: fields[0],
			NewMode: fields[1],
			OldBlob: fields[2],
			NewBlob: fields[3],
		})
	}
	return stats, nil
}

type numStat struct {
	added, deleted int
	binary         bool
}

// parseNumstat parses `git diff-tree -r --no-renames --numstat -z` output.
// Each entry is "<added>\t<deleted>\t<path>\x00".
func parseNumstat(out string) map[string]numStat {
	res := map[string]numStat{}
	for _, entry := range strings.Split(out, "\x00") {
		if entry == "" {
			continue
		}
		cols := strings.SplitN(entry, "\t", 3)
		if len(cols) != 3 {
			continue
		}
		if cols[0] == "-" || cols[1] == "-" {
			res[cols[2]] = numStat{binary: true}
			continue
		}
		add, _ := strconv.Atoi(cols[0])
		del, _ := strconv.Atoi(cols[1])
		res[cols[2]] = numStat{added: add, deleted: del}
	}
	return res
}

// RawDiff returns the unified diff between base and candidate restricted to the
// given paths (or all non-closing paths for taskID when paths is empty).
func (t *Trunk) RawDiff(ctx context.Context, base, candidate, taskID string, paths []string) (string, error) {
	args := []string{"diff", "--no-renames", base, candidate, "--"}
	if len(paths) > 0 {
		args = append(args, paths...)
	} else {
		args = append(args, ".")
		if taskID != "" {
			args = append(args,
				":(exclude)docs/spindle/closed/"+taskID+".tsv",
				":(exclude)"+tasksDir+"/"+taskID,
			)
		}
	}
	out, err := t.repo.Run(ctx, nil, args...)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
