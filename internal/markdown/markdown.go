// Package markdown finds the few structures of a Markdown file that spindle
// checks: fenced blocks and open questions.
package markdown

import (
	"regexp"
	"strings"
)

// Markdown allows up to three spaces before a list item or a heading, and a
// tab in place of the space after the marker.
var (
	listItemPattern = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d+[.)])[ \t]`)
	// sectionPattern matches a heading of level one or two.
	sectionPattern = regexp.MustCompile(`^ {0,3}#{1,2}(?:[ \t]|$)`)
	// openQuestionsPattern matches the heading "Open questions" of level two,
	// which may carry a count or a colon, as in "## Open questions (2)".
	openQuestionsPattern = regexp.MustCompile(`(?i)^ {0,3}##[ \t]+open questions(?:[ \t(:]|$)`)
)

// OpenQuestion returns the 1-based line of the first list item inside an
// ## Open questions section, or 0 when there is none. A section ends at the
// next level-one or level-two heading. Lines inside fenced blocks are skipped.
func OpenQuestion(src string) int {
	var marker string
	fenced, open := false, false
	for i, raw := range strings.Split(src, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimLeft(line, " ")
		indent := len(line) - len(trimmed)
		if fenced {
			if indent <= 3 && FenceCloses(trimmed, marker) {
				fenced = false
			}
			continue
		}
		if indent <= 3 {
			if m, _ := FenceOpen(trimmed); m != "" {
				fenced, marker = true, m
				continue
			}
		}
		if sectionPattern.MatchString(line) {
			open = openQuestionsPattern.MatchString(line)
			continue
		}
		if open && listItemPattern.MatchString(line) {
			return i + 1
		}
	}
	return 0
}

// FenceOpen reports the fence marker and info string when trimmed opens a
// fence (``` or ~~~, three or more characters).
func FenceOpen(trimmed string) (string, string) {
	if !strings.HasPrefix(trimmed, "```") && !strings.HasPrefix(trimmed, "~~~") {
		return "", ""
	}
	c := trimmed[0]
	n := 0
	for n < len(trimmed) && trimmed[n] == c {
		n++
	}
	info := strings.TrimSpace(trimmed[n:])
	if c == '`' && strings.Contains(info, "`") {
		return "", "" // CommonMark: a backtick fence's info string has no backticks
	}
	return strings.Repeat(string(c), n), info
}

// FenceCloses reports whether trimmed closes a fence opened with marker: the
// same character, at least as many of them, and nothing else.
func FenceCloses(trimmed, marker string) bool {
	t := strings.TrimRight(trimmed, " \t\r")
	return len(t) >= len(marker) && strings.Trim(t, marker[:1]) == ""
}
