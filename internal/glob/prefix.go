package glob

import "strings"

// Prefix returns the leading path segments of pattern without wildcards. It
// is "", the root, when the first segment has one.
func Prefix(pattern string) string {
	pattern = strings.TrimSuffix(pattern, "/")
	i := strings.IndexAny(pattern, wildcards)
	if i < 0 {
		return pattern
	}
	return pattern[:max(0, strings.LastIndex(pattern[:i], "/"))]
}

// Within reports whether p is dir or lies under it. "" is the root.
func Within(dir, p string) bool {
	return dir == "" || p == dir || (strings.HasPrefix(p, dir) && p[len(dir)] == '/')
}

// PrefixesCollide reports whether the prefix of one pattern contains that of
// the other. Two patterns that match one common file always do: both prefixes
// are then the file or one of its parent folders. So this needs no list of
// tracked files, and it also holds for files that do not exist yet.
func PrefixesCollide(a, b string) bool {
	pa, pb := Prefix(a), Prefix(b)
	return Within(pa, pb) || Within(pb, pa)
}
