package skills

import (
	_ "embed"
	"strings"
)

//go:embed using-spindle/SKILL.md
var usingSpindleRaw string

// UsingSpindle returns the using-spindle skill markdown with its leading YAML
// front matter stripped.
func UsingSpindle() string {
	return stripFrontMatter(usingSpindleRaw)
}

// stripFrontMatter removes a leading YAML front matter block delimited by
// "---" lines, matching the behavior of hooks/run-hook.
func stripFrontMatter(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return strings.TrimSpace(s)
	}
	rest := s[len("---\n"):]
	for len(rest) > 0 {
		line, after, found := strings.Cut(rest, "\n")
		if line == "---" {
			return strings.TrimSpace(after)
		}
		if !found {
			break
		}
		rest = after
	}
	return strings.TrimSpace(s)
}
