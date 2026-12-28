// Package glob matches repo-relative, slash-separated paths with git's
// :(glob) pathspec rules.
package glob

import (
	"path"
	"strings"
)

// Match reports whether the slash-separated, repo-relative path matches
// pattern, selecting the same paths as git does for ToPathspec(pattern).
// Patterns are anchored at the repo root. The empty pattern matches every
// path (the whole tree). A pattern without wildcards ("*?[\\") names a path
// and everything under it: "sub" matches sub and sub/b.md. Otherwise a "**"
// segment matches zero or more path segments, except a trailing "**" that
// needs at least one segment (so "docs/**" matches docs/x but not docs). "*"
// and "?" match within one segment, and wildcard patterns do not match
// below a directory ("a*" does not match ab/c). Git checks a literal name
// first, so a pattern equal to p, or to a leading directory of p, matches
// before the wildcard rules apply: "app/[id]/page.tsx" matches that file.
func Match(pattern, p string) bool {
	if pattern == "" {
		return true
	}
	base := strings.TrimSuffix(pattern, "/")
	if p == base || strings.HasPrefix(p, base+"/") {
		return true
	}
	if !HasWildcard(pattern) {
		return false
	}
	return matchSegments(split(pattern), split(p))
}

// wildcards are the characters that make a pattern more than a name.
const wildcards = `*?[\`

// HasWildcard reports whether pattern is more than the name of a file or folder.
func HasWildcard(pattern string) bool { return strings.ContainsAny(pattern, wildcards) }

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "/")
}

func matchSegments(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		if len(pat) == 1 {
			// A trailing ** needs at least one segment: docs/** matches
			// docs/x but not docs, as git's :(glob) pathspec does.
			return len(segs) > 0
		}
		for k := 0; k <= len(segs); k++ {
			if matchSegments(pat[1:], segs[k:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	segment, ok := translate(pat[0])
	if !ok {
		return false
	}
	if ok, err := path.Match(segment, segs[0]); err != nil || !ok {
		return false
	}
	return matchSegments(pat[1:], segs[1:])
}

// ToPathspec returns pattern as a git pathspec with the :(glob) magic, so git
// applies the same rules as Match, literal names and the empty pattern included.
func ToPathspec(pattern string) string {
	return ":(glob)" + pattern
}

// LiteralPathspec returns path as a git pathspec with the :(literal) magic,
// so git matches the name exactly, wildcard characters included. File paths
// use it; config patterns use ToPathspec.
func LiteralPathspec(path string) string {
	return ":(literal)" + path
}
