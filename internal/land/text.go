package land

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
)

// GitHub refuses longer texts. The commit has the whole text.
const (
	maxTitle = 256
	maxBody  = 65536
)

// The marks around the part of a text that spindle wrote. GitHub does not show
// them. The first one also holds a hash of the title that spindle wrote. A
// title with another hash is that of a person.
const (
	beginMark = "<!-- spindle:begin %s, replaced by spindle down to the end mark; write above or below -->"
	endMark   = "<!-- spindle:end -->"
)

var beginning = regexp.MustCompile(`<!-- spindle:begin ([0-9a-f]{12})\b[^\n]*?-->`)

// compose returns the title and the text that pr gets for a candidate. Only
// what spindle wrote is replaced. A text without the marks belongs to a person,
// and the part of spindle goes below it. For a pull request that is not open
// yet, pr is empty. When the text of a person leaves no room for the marks,
// nothing changes.
func compose(pr PullRequest, title, body string) (string, string) {
	title = cut(strings.Join(strings.Fields(title), " "), maxTitle, "...")
	// The editor on the site changes the line ends.
	before, after := strings.ReplaceAll(pr.Body, "\r\n", "\n"), ""
	ours := pr == PullRequest{}
	// With a mark deleted by hand, the last pair is the one that belongs together.
	if all := beginning.FindAllStringSubmatchIndex(before, -1); len(all) > 0 {
		at := all[len(all)-1]
		if _, rest, ok := strings.Cut(before[at[1]:], endMark); ok {
			ours = before[at[2]:at[3]] == titleHash(pr.Title)
			before, after = before[:at[0]], rest
		}
	}
	if before != "" && !strings.HasSuffix(before, "\n") {
		before += "\n\n"
	}
	before += fmt.Sprintf(beginMark, titleHash(title)) + "\n"
	after = "\n" + endMark + after
	// The report of a builder may quote the marks.
	body = strings.ReplaceAll(strings.TrimSpace(body), "<!-- spindle:", "<!-- spindle :")
	room := maxBody - len([]rune(before)) - len([]rune(after))
	if room < 0 {
		return pr.Title, pr.Body
	}
	body = cut(body, room, "\n\n(cut here; the message of the commit has the whole text)")
	if !ours {
		title = pr.Title
	}
	return title, before + body + after
}

func titleHash(title string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(title)))[:12]
}

// cut shortens s to max characters, with end as the last of them. It
// returns nothing when there is no room for end.
func cut(s string, max int, end string) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if keep := max - len([]rune(end)); keep >= 0 {
		return string(r[:keep]) + end
	}
	return ""
}
