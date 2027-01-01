// Package markdown finds the few structures of a Markdown file that spindle
// checks: fenced blocks and open questions.
package markdown

import (
	"path"
	"regexp"
	"slices"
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
	// decisionsHeadingPattern matches the heading "Decisions" of level two.
	decisionsHeadingPattern = regexp.MustCompile(`(?i)^ {0,3}##[ \t]+decisions(?:[ \t(:]|$)`)

	tbdPattern                = regexp.MustCompile(`(?i)\bTBD\b`)
	openQuestionMarkerPattern = regexp.MustCompile(`(?i)\bOPEN[ \t]+QUESTION\b`)
	todoFixmePattern          = regexp.MustCompile(`(?i)\b(?:TODO|FIXME):`)
	tripleQuestionPattern     = regexp.MustCompile(`(?:^|[\s(\[-])(\?{3,})(?:$|[\s.,;!)\]])`)
	mdLinkPattern             = regexp.MustCompile(`\[[^\]]*\]\(([^)]+)\)`)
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

// eachNonFencedLine invokes fn for every 1-based line outside fenced code blocks.
// Iteration stops early when fn returns false.
func eachNonFencedLine(src string, fn func(lineNum int, line string) bool) {
	var marker string
	fenced := false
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
		if !fn(i+1, line) {
			return
		}
	}
}

// HasDecisions reports whether src contains a level-two "## Decisions" heading
// (case-insensitive) outside fenced code blocks.
func HasDecisions(src string) bool {
	found := false
	eachNonFencedLine(src, func(_ int, line string) bool {
		if decisionsHeadingPattern.MatchString(line) {
			found = true
			return false
		}
		return true
	})
	return found
}

// UnresolvedMarker scans src outside fenced code blocks and inline backtick
// code spans for unresolved placeholder markers (TBD, OPEN QUESTION, TODO:,
// FIXME:, or standalone ???) and returns the 1-based line number and matched
// token, or (0, "") when none are found.
func UnresolvedMarker(src string) (int, string) {
	var (
		foundLine   int
		foundMarker string
	)
	eachNonFencedLine(src, func(lineNum int, line string) bool {
		prose := stripInlineCode(line)
		if m := tbdPattern.FindString(prose); m != "" {
			foundLine, foundMarker = lineNum, m
			return false
		}
		if m := openQuestionMarkerPattern.FindString(prose); m != "" {
			foundLine, foundMarker = lineNum, m
			return false
		}
		if m := todoFixmePattern.FindString(prose); m != "" {
			foundLine, foundMarker = lineNum, m
			return false
		}
		if sub := tripleQuestionPattern.FindStringSubmatch(prose); len(sub) > 1 {
			foundLine, foundMarker = lineNum, sub[1]
			return false
		}
		return true
	})
	return foundLine, foundMarker
}

// ReferencedSpindlePaths returns deduplicated, clean repo-relative file paths
// under "docs/spindle/" explicitly referenced in markdown links or inline code
// spans outside fenced code blocks. URLs, glob patterns, directory paths, and
// ellipsis placeholders (e.g. "docs/spindle/.../mocks/") are ignored.
func ReferencedSpindlePaths(src string) []string {
	var out []string
	add := func(raw string) {
		p, ok := normalizeSpindleRef(raw)
		if ok && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	eachNonFencedLine(src, func(_ int, line string) bool {
		for _, sub := range mdLinkPattern.FindAllStringSubmatch(line, -1) {
			if len(sub) > 1 {
				target := strings.TrimSpace(sub[1])
				if strings.HasPrefix(target, "<") {
					if end := strings.IndexByte(target, '>'); end > 1 {
						target = target[1:end]
					}
				} else if fields := strings.Fields(target); len(fields) > 0 {
					target = fields[0]
				}
				add(target)
			}
		}
		for _, span := range inlineCodeSpans(line) {
			add(span)
		}
		return true
	})
	return out
}

func normalizeSpindleRef(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(lower, "file://") {
		return "", false
	}
	if i := strings.IndexAny(s, "#?"); i >= 0 {
		s = s[:i]
	}
	s = strings.ReplaceAll(s, `\`, "/")
	s = strings.TrimPrefix(s, "./")
	if !strings.HasPrefix(s, "docs/spindle/") {
		return "", false
	}
	if strings.HasSuffix(s, "/") || strings.Contains(s, "...") || strings.ContainsAny(s, "*?[{\x60<> \t\r\n") {
		return "", false
	}
	clean := path.Clean(s)
	if clean == "docs/spindle" || !strings.HasPrefix(clean, "docs/spindle/") || slices.Contains(strings.Split(clean, "/"), "..") {
		return "", false
	}
	return clean, true
}

// stripInlineCode replaces CommonMark inline backtick code spans with a space.
func stripInlineCode(line string) string {
	if !strings.ContainsRune(line, '`') {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	for i := 0; i < len(line); {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++
			continue
		}
		n := 0
		for i+n < len(line) && line[i+n] == '`' {
			n++
		}
		end := findClosingBackticks(line, i+n, n)
		if end < 0 {
			b.WriteString(line[i : i+n])
			i += n
			continue
		}
		b.WriteByte(' ')
		i = end + n
	}
	return b.String()
}

// inlineCodeSpans extracts the text inside CommonMark inline backtick code spans.
func inlineCodeSpans(line string) []string {
	if !strings.ContainsRune(line, '`') {
		return nil
	}
	var spans []string
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(line) && line[i+n] == '`' {
			n++
		}
		end := findClosingBackticks(line, i+n, n)
		if end < 0 {
			i += n
			continue
		}
		spans = append(spans, strings.TrimSpace(line[i+n:end]))
		i = end + n
	}
	return spans
}

func findClosingBackticks(line string, start, n int) int {
	for j := start; j < len(line); {
		if line[j] != '`' {
			j++
			continue
		}
		run := 0
		for j+run < len(line) && line[j+run] == '`' {
			run++
		}
		if run == n {
			return j
		}
		j += run
	}
	return -1
}
