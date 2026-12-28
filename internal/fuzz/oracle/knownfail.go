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

// The backend levels an episode runs at. A seeded entry matches only
// episodes of its seed's level.
const (
	LevelEngine = "engine"
	LevelGraph  = "graph"
)

// level is the level e's seed scopes it to, or "" for a seedless entry.
func (e KnownEntry) level() string {
	lvl, _, _ := strings.Cut(e.Seed, ":")
	if lvl == "-" {
		return ""
	}
	return lvl
}

// Facts is what an episode noted, which an entry is matched against.
type Facts struct {
	// Features are the noted features.
	Features []string
	// Paths maps a feature to the paths its faults left unowned.
	Paths map[string][]string
	// Level is the backend level the episode ran at.
	Level string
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
			if slices.Contains(e.Features, "") {
				return nil, fmt.Errorf("line %d: features %q have an empty segment", n, f[2])
			}
		}
		if lvl, file, _ := strings.Cut(e.Seed, ":"); e.Seed != "-" && (lvl != LevelEngine && lvl != LevelGraph || file == "") {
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

// Match returns, in file order, the ids of the entries that match v under
// f. An entry matches when its invariant is v's, its seed's level (if any)
// is f.Level, every feature of it is in f.Features, and its detail is "*"
// or a substring of "<step>: <detail>" of v.
//
// A violation that lists its subjects is scoped further: the uncommitted paths
// of a stuck run, and the replan steps an endless run repeats. An entry matches
// only when its features' paths in f.Paths hold one of the subjects, and the
// violation matches at all only when the matching entries' paths together hold
// every one of them. So a fault in one task cannot mask a stuck or endless run
// another task caused.
func (k KnownFailing) Match(v Violation, f Facts) []string {
	var matched []KnownEntry
	text := v.Step + ": " + v.Detail
	for _, e := range k {
		if e.Invariant != v.Invariant || (e.Detail != "*" && !strings.Contains(text, e.Detail)) {
			continue
		}
		if lvl := e.level(); lvl != "" && lvl != f.Level {
			continue
		}
		if !allIn(e.Features, f.Features) {
			continue
		}
		matched = append(matched, e)
	}
	paths := subjects(v)
	var ids []string
	covered := map[string]bool{}
	for _, e := range matched {
		if len(paths) == 0 {
			ids = append(ids, e.ID)
			continue
		}
		hit := false
		for _, feat := range e.Features {
			for _, p := range f.Paths[feat] {
				if slices.Contains(paths, p) {
					covered[p] = true
					hit = true
				}
			}
		}
		if hit {
			ids = append(ids, e.ID)
		}
	}
	for _, p := range paths {
		if !covered[p] {
			return nil
		}
	}
	return ids
}

const (
	// uncommittedMarker precedes the path list in a stuck violation's detail.
	uncommittedMarker = "uncommitted paths: "
	// ReplanMarker precedes the step list in the detail of a termination
	// violation whose last pass had only consultant replans ready.
	ReplanMarker = "consultant replan ready again: "
)

// subjects returns what a stuck violation lists after uncommittedMarker and a
// termination violation after ReplanMarker, or nil for any other violation.
func subjects(v Violation) []string {
	marker := ""
	switch v.Invariant {
	case Stuck:
		marker = uncommittedMarker
	case Termination:
		marker = ReplanMarker
	default:
		return nil
	}
	_, rest, ok := strings.Cut(v.Detail, marker)
	if !ok || rest == "" {
		return nil
	}
	return strings.Split(rest, ", ")
}

func allIn(want, have []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}
