package glob

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// bracePattern finds the alternatives of a shell, such as "{a,b}" and "{1..3}".
var bracePattern = regexp.MustCompile(`\{[^{}]*(,|\.\.)[^{}]*\}`)

// escapePattern finds the characters that a backslash makes literal.
var escapePattern = regexp.MustCompile(`\\.`)

// Check says what is wrong with a glob that a person wrote and the way out, or
// "" twice. It refuses a glob that leaves the repository, or that matches
// nothing because it is written in a form that git does not know. purpose says
// what the globs list, such as "what the task will change".
//
// It cannot find every path that is written with the separator of Windows:
// `a\*.go` and `a\[id]` are also the right way to name such a file.
func Check(g, purpose string) (rule, fix string) {
	clean := path.Clean(g)
	folder := strings.TrimSuffix(g, "/")
	refuse := func(rule, fix string) (string, string) { return fmt.Sprintf("glob %q %s", g, rule), fix }
	const nothing = "matches nothing in this form"
	switch {
	case strings.TrimSpace(g) == "":
		return "an empty glob matches the whole repository", `write "**" if you mean that, or remove it`
	case strings.TrimSpace(g) != g:
		return refuse("starts or ends with a blank", fmt.Sprintf("write %q", strings.TrimSpace(g)))
	case g[0] == '!':
		return refuse("cannot leave files out", fmt.Sprintf("list only %s, or write %q if the name starts with that character", purpose, `\`+g))
	case g[0] == ':':
		return refuse("is a pathspec of git", fmt.Sprintf("write only the path, or write %q if the name starts with that character", `\`+g))
	case path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../"):
		return refuse("leaves the repository", "write a path relative to the root of the repository")
	case clean == ".":
		return refuse(nothing, `write "**"`)
	case clean != folder:
		return refuse(nothing, fmt.Sprintf("write %q", clean))
	case separates(g):
		return refuse("holds a backslash that looks like a separator of folders", `write "/" between folders. If the backslash is an escape, remove it, or write "[*]" for a star`)
	case !Valid(g):
		return refuse("is malformed", `close each "[" before the next "/", with a character or a known name such as [:alpha:] in it, or write "\\[" for the character itself`)
	case bracePattern.MatchString(escapePattern.ReplaceAllString(g, "")):
		return refuse("lists alternatives in braces, which match nothing", `write one glob for each, or "\\{" for the character itself`)
	case folder != g && path.Base(folder) == "**":
		return refuse(nothing, fmt.Sprintf("write %q", folder))
	case folder != g && HasWildcard(g):
		return refuse(nothing, fmt.Sprintf("write %q", folder+"/**"))
	}
	return "", ""
}

// escapable are the characters for which a backslash can make a difference, in
// a class or outside, or which people escape because a shell reads them.
const escapable = `*?[]{}\!:^-,`

// separates reports whether g holds a backslash that no one needs as an escape.
// In `a\b` it changes nothing, and `a\**` names files that start with a star,
// where "a/**" is nearly always meant.
func separates(g string) bool {
	for i := 0; i < len(g); i++ {
		if g[i] != '\\' {
			continue
		}
		i++
		if i == len(g) || strings.IndexByte(escapable, g[i]) < 0 || strings.HasPrefix(g[i:], "**") {
			return true
		}
	}
	return false
}
