package oracle

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// KnownEntry is one known-failing scenario. Detail "*" matches any detail;
// Seed is "-" (a pinned Go scenario), "engine:<file>" or "graph:<file>".
type KnownEntry struct {
	ID, Invariant string
	Features      []string
	Detail, Seed  string
	Ref           string
}

// KnownFailing is the parsed known-failing list, in file order.
type KnownFailing []KnownEntry

// LoadKnownFailing reads and parses the list at path. A missing file is an
// error: the list is required.
func LoadKnownFailing(path string) (KnownFailing, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("known-failing list: %w", err)
	}
	return ParseKnownFailing(string(b))
}

// ParseKnownFailing parses lines of "id | invariant | features | detail |
// seed | ref". Blank lines and lines starting with "#" are skipped.
func ParseKnownFailing(src string) (KnownFailing, error) {
	var out KnownFailing
	seen := map[string]bool{}
	for i, line := range strings.Split(src, "\n") {
		n := i + 1
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "|")
		if len(f) != 6 {
			return nil, fmt.Errorf("line %d: want 6 fields, got %d", n, len(f))
		}
		for j := range f {
			f[j] = strings.TrimSpace(f[j])
			if f[j] == "" {
				return nil, fmt.Errorf("line %d: field %d is empty", n, j+1)
			}
		}
		e := KnownEntry{ID: f[0], Invariant: f[1], Detail: f[3], Seed: f[4], Ref: f[5]}
		if !slices.Contains(Invariants(), e.Invariant) {
			return nil, fmt.Errorf("line %d: unknown invariant %q", n, e.Invariant)
		}
		if f[2] != "-" {
			e.Features = strings.Split(f[2], "+")
		}
		if e.Seed != "-" && !strings.HasPrefix(e.Seed, "engine:") && !strings.HasPrefix(e.Seed, "graph:") {
			return nil, fmt.Errorf("line %d: seed %q must be -, engine:<file> or graph:<file>", n, e.Seed)
		}
		if seen[e.ID] {
			return nil, fmt.Errorf("line %d: duplicate id %q", n, e.ID)
		}
		seen[e.ID] = true
		out = append(out, e)
	}
	return out, nil
}

// Match returns, in file order, the ids of the entries whose invariant is
// v's, whose features all appear in features, and whose detail is "*" or a
// substring of v.Detail.
func (k KnownFailing) Match(v Violation, features []string) []string {
	var ids []string
	for _, e := range k {
		if e.Invariant != v.Invariant || (e.Detail != "*" && !strings.Contains(v.Detail, e.Detail)) {
			continue
		}
		ok := true
		for _, f := range e.Features {
			if !slices.Contains(features, f) {
				ok = false
				break
			}
		}
		if ok {
			ids = append(ids, e.ID)
		}
	}
	return ids
}
