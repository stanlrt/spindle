package skills

import (
	"embed"
	"io/fs"
	"path"
	"slices"
	"strings"
)

//go:embed using-spindle/SKILL.md
var usingSpindleRaw string

//go:embed */SKILL.md
var allFS embed.FS

// Skill is one embedded Spindle skill document.
type Skill struct {
	Name    string
	Content []byte
}

// All returns every embedded Spindle skill sorted by Name.
func All() []Skill {
	matches, err := fs.Glob(allFS, "*/SKILL.md")
	if err != nil {
		return nil
	}
	slices.Sort(matches)
	out := make([]Skill, 0, len(matches))
	for _, p := range matches {
		data, err := allFS.ReadFile(p)
		if err != nil {
			continue
		}
		out = append(out, Skill{
			Name:    path.Dir(p),
			Content: data,
		})
	}
	return out
}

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
