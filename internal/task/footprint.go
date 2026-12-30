package task

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/glob"
)

// footprint is what a task covers: globs and the names of files. excluded holds
// globs of landed parts whose files have left this task's footprint.
type footprint struct {
	globs, files, excluded []string
}

// newFootprint leaves out what shared and excluded (landed parts) cover.
func newFootprint(globs, files, shared []string, excluded ...string) footprint {
	out := slices.Concat(shared, excluded)
	covered := func(p string) bool {
		return slices.ContainsFunc(out, func(s string) bool { return covers(s, p) })
	}
	excludedFile := func(p string) bool {
		return slices.ContainsFunc(out, func(s string) bool { return Matches(s, p) })
	}
	return footprint{
		globs:    slices.DeleteFunc(slices.Clone(globs), covered),
		files:    slices.DeleteFunc(slices.Clone(files), excludedFile),
		excluded: slices.Clone(excluded),
	}
}

// collide says on what a task that wants to start with the given globs
// collides with f, or "".
func (f footprint) collide(globs []string) string {
	for _, own := range globs {
		if len(f.excluded) > 0 && slices.ContainsFunc(f.excluded, func(s string) bool { return covers(s, own) }) {
			continue // own lies completely inside a landed part that left f's footprint
		}
		if on := Overlap([]string{own}, f.globs); on != "" {
			return on
		}
		prefix := glob.Prefix(own)
		for _, file := range f.files {
			if glob.Within(prefix, file) && Matches(own, file) {
				return fmt.Sprintf("%q and the changed file %q", own, file)
			}
		}
	}
	return ""
}

// Overlap names the first two globs of the lists that may match a common file,
// which need not exist yet, or "".
func Overlap(a, b []string) string {
	for _, own := range a {
		for _, g := range b {
			if glob.PrefixesCollide(own, g) {
				return fmt.Sprintf("%q and %q", own, g)
			}
		}
	}
	return ""
}

// Matches reports whether g matches the file. "app/[id]/**" may mean a
// folder with brackets in its name, although git reads a class of characters.
// So both readings count: a match too many only delays a start or runs a
// check, and one too few would hide a file.
func Matches(g, file string) bool {
	if glob.Match(g, file) {
		return true
	}
	if !strings.Contains(g, "[") {
		return false
	}
	names, segments := strings.Split(file, "/"), strings.Split(g, "/")
	for i, s := range segments {
		if slices.Contains(names, s) {
			segments[i] = strings.ReplaceAll(s, "[", `\[`)
		}
	}
	return glob.Match(strings.Join(segments, "/"), file)
}

// covers reports whether every file that g can match is shared.
//
// A g with wildcards is covered only by the same glob, or by a shared folder
// that contains it. A g without wildcards may name a file or a folder,
// and nothing here can tell. It counts as a file when the shared glob names it
// at least in part, as "*.lock" does and "*" does not. "**" at the end covers
// folders too.
func covers(shared, g string) bool {
	if shared == g {
		return true
	}
	dir := glob.Prefix(shared)
	wholeFolder := !glob.HasWildcard(shared) || shared == path.Join(dir, "**")
	if wholeFolder && glob.Within(dir, g) {
		return true
	}
	last := path.Base(shared)
	names := last == "**" || !anyName.MatchString(last)
	return names && !glob.HasWildcard(g) && glob.Match(shared, g)
}

// anyName matches a segment of a glob in which no character is fixed.
var anyName = regexp.MustCompile(`^(\*|\?|\[[^\]]*\])+$`)
