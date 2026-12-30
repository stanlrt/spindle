// Package pathclass groups repo paths into classes by glob and finds the
// module roots that own a set of paths.
package pathclass

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/stanlrt/spindle/internal/glob"
)

const (
	// Docs is the class whose paths never count as code changes.
	Docs = "docs"
	// Schema is the class whose files send a task to plan mode and add the
	// data-migration risk tag.
	Schema = "schema"
	// Unclassified is the pseudo-class for paths that match no class.
	Unclassified = "unclassified"
)

// Classify maps each class to the paths that match one of its globs. A path
// may be in several classes. A path that matches no class is listed under
// Unclassified. Classes with no match are absent. Lists are sorted and
// deduplicated.
func Classify(classes map[string][]string, paths []string) map[string][]string {
	out := make(map[string][]string)
	names := make([]string, 0, len(classes))
	for name := range classes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, p := range uniqueSorted(paths) {
		matched := false
		for _, name := range names {
			if matchAny(classes[name], p) {
				out[name] = append(out[name], p)
				matched = true
			}
		}
		if !matched {
			out[Unclassified] = append(out[Unclassified], p)
		}
	}
	return out
}

// CodeChanged reports whether any path sits in a class not listed in docs,
// including Unclassified. A path listed in a docs class and in a code class
// counts as code.
func CodeChanged(classified map[string][]string, docs []string) bool {
	for name, paths := range classified {
		if !slices.Contains(docs, name) && len(paths) > 0 {
			return true
		}
	}
	return false
}

// InClasses returns the sorted, unique paths that classified lists under any
// of classes.
func InClasses(classified map[string][]string, classes []string) []string {
	var out []string
	for _, c := range classes {
		out = append(out, classified[c]...)
	}
	return uniqueSorted(out)
}

// ModuleRoots returns the sorted, unique module root of each path, relative to
// root ("." for the repo root). A path's module root is the nearest directory,
// from the path's own directory upward, that holds a file whose base name
// matches a marker glob. Paths need not exist: the walk starts at the nearest
// existing ancestor. Without a marker, the root is the path's first segment,
// or "." for a root file.
func ModuleRoots(root string, markers []string, paths []string) []string {
	cache := make(map[string]bool)
	seen := make(map[string]bool)
	var roots []string
	for _, p := range paths {
		r := moduleRoot(root, markers, p, cache)
		if !seen[r] {
			seen[r] = true
			roots = append(roots, r)
		}
	}
	sort.Strings(roots)
	return roots
}

func moduleRoot(root string, markers []string, p string, cache map[string]bool) string {
	clean := path.Clean(filepath.ToSlash(p))
	escapes := path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../")
	if !escapes && len(markers) > 0 {
		dir := path.Dir(clean)
		for dir != "." && !isDir(root, dir) {
			dir = path.Dir(dir)
		}
		for {
			if hasMarker(root, dir, markers, cache) {
				return dir
			}
			if dir == "." {
				break
			}
			dir = path.Dir(dir)
		}
	}
	first, _, found := strings.Cut(clean, "/")
	if !found {
		return "."
	}
	return first
}

func hasMarker(root, dir string, markers []string, cache map[string]bool) bool {
	if v, ok := cache[dir]; ok {
		return v
	}
	found := false
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if matchAny(markers, e.Name()) {
				found = true
				break
			}
		}
	}
	cache[dir] = found
	return found
}

func isDir(root, dir string) bool {
	fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir)))
	return err == nil && fi.IsDir()
}

func matchAny(patterns []string, p string) bool {
	for _, pat := range patterns {
		// glob.Match treats "" as match-all; an empty class glob or marker
		// is a config slip and must not claim every path.
		if pat != "" && glob.Match(pat, p) {
			return true
		}
	}
	return false
}

// Escapes reports whether a filepath.Rel result leaves its base. It checks
// only "..", so "..x" and "..." are not escapes. Callers keep their own err
// and "." checks.
func Escapes(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func uniqueSorted(paths []string) []string {
	out := slices.Clone(paths)
	slices.Sort(out)
	return slices.Compact(out)
}
