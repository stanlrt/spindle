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
type DiffStat struct {
	Path    string
	OldMode string
	NewMode string
	OldBlob string
	NewBlob string
	Added   int
	Deleted int
	Binary  bool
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
	for i := range rawEntries {
		e := &rawEntries[i]
		if ns, ok := numStats[e.Path]; ok {
			e.Added, e.Deleted, e.Binary = ns.added, ns.deleted, ns.binary
		}
	}
	return HashDiffStats(rawEntries), rawEntries, nil
}

// HashDiffStats computes the deterministic SHA-256 review key over a slice of
// DiffStat entries (identical to ReviewKey when given all non-closing entries).
func HashDiffStats(stats []DiffStat) string {
	sorted := slices.Clone(stats)
	slices.SortFunc(sorted, func(a, b DiffStat) int {
		return strings.Compare(a.Path, b.Path)
	})
	h := sha256.New()
	for _, e := range sorted {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00", e.OldMode, e.NewMode, e.OldBlob, e.NewBlob, e.Path)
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
