package taskstatus

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/stanlrt/spindle/internal/termwidth"
)

// The limits of the width of a line. A longer line is hard to read, and in a
// narrower one hardly a word fits beside the labels.
const (
	mostWidth  = 100
	leastWidth = 40
)

// page collects lines.
type page struct {
	b strings.Builder
	// width is the number of cells that a line of prose may take.
	width int
}

func newPage(width int) *page {
	if width <= 0 {
		width = mostWidth
	}
	return &page{width: min(max(width, leastWidth), mostWidth)}
}

func (p *page) String() string { return p.b.String() }

// exact writes a line that is never cut: a command, a path or an address.
func (p *page) exact(indent int, s string) {
	p.b.WriteString(strings.TrimRight(strings.Repeat(" ", indent)+printable(s), " ") + "\n")
}

// line writes one line of prose and cuts it at the width.
func (p *page) line(indent int, s string) {
	p.b.WriteString(strings.TrimRight(strings.Repeat(" ", indent)+cut(clean(s), p.width-indent), " ") + "\n")
}

// head writes the id and the title of a task. Without enough room, each part
// gets its own line, and the title never starts one.
func (p *page) head(indent int, id, title, after string) {
	room := p.width - indent - termwidth.Width(after)
	name := p.id(indent, id)
	all := name + ": " + clean(title)
	switch {
	case clean(title) == "" && (after == ":" || termwidth.Width(name) <= room):
		p.exact(indent, name+after)
	case clean(title) != "" && (termwidth.Width(all) <= room || termwidth.Width(name)+14 <= room):
		p.exact(indent, cut(all, room)+after)
	default:
		p.exact(indent, name)
		if clean(title) != "" {
			p.line(indent+2, beside+title)
		}
		if after != "" {
			p.line(indent+2, after)
		}
	}
}

// beside comes before a text that belongs beside an id, but has no room there.
const beside = "· "

// id writes an id in full, or two ids could look the same. The name of a
// folder that is no id is cut, because it may hold anything.
func (p *page) id(indent int, id string) string {
	if plainID.MatchString(id) {
		return id
	}
	return cut(show(id), p.width-indent-20)
}

// about writes a line that ends in a command about the task. A terminal
// breaks a long line anywhere, and the name of a folder could then look like
// another command. So a long line needs an id that holds no blank.
func (p *page) fitsAbout(indent int, id, line string) bool {
	return plainID.MatchString(id) || indent+termwidth.Width(line) <= p.width
}

func (p *page) about(indent int, id, line string) bool {
	if !p.fitsAbout(indent, id, line) {
		return false
	}
	p.exact(indent, line)
	return true
}

// address writes where to look at something. One with a blank is none.
func (p *page) address(indent int, s string) {
	if strings.ContainsFunc(s, unicode.IsSpace) {
		p.quote(indent, s, 0)
		return
	}
	p.exact(indent, s)
}

// text writes spindle's own prose over as many lines as it needs.
func (p *page) text(indent int, s string) {
	for _, l := range wrap(clean(s), p.width-indent, 0) {
		p.exact(indent, l)
	}
}

// mark starts each line that spindle only repeats.
const mark = "> "

// quote writes what someone else said over at most limit lines, 0 for any
// number. It reports whether something was cut.
func (p *page) quote(indent int, s string, limit int) (short bool) {
	room := p.width - indent - len(mark)
	lines := wrap(clean(s), room, limit)
	for _, l := range lines {
		p.exact(indent, mark+l)
	}
	return len(wrap(clean(s), room, 0)) > len(lines)
}

// items writes words and all ids. It breaks lines only between two ids.
func (p *page) items(indent int, words string, ids []string) {
	for i, l := range wrapItems(words, p.shown(ids), p.width-indent-2) {
		if i > 0 {
			l = "  " + l
		}
		p.exact(indent, l)
	}
}

// shown writes each id for reading.
func (p *page) shown(ids []string) []string {
	var out []string
	for _, id := range ids {
		out = append(out, p.id(labelWidth, id))
	}
	return out
}

func wrapItems(words string, items []string, n int) []string {
	parts := slices.Clone(items)
	for i := range len(parts) - 1 {
		parts[i] += ","
	}
	return pack(words, parts, n)
}

func pack(words string, parts []string, n int) []string {
	var out []string
	line := words
	for _, part := range parts {
		switch {
		case line == "":
			line = part
		case termwidth.Width(line+" "+part) > n:
			out, line = append(out, line), part
		default:
			line += " " + part
		}
	}
	return append(out, line)
}

// section starts a new part of the text.
func (p *page) section(title string) {
	p.gap()
	p.text(0, title)
}

func (p *page) gap() {
	if p.b.Len() > 0 {
		p.b.WriteString("\n")
	}
}

// rows writes two columns. A long name pushes only its own text to the right,
// or to the next line where too little room is left.
func (p *page) rows(indent int, rows [][2]string) {
	const least = 20
	most := max(0, min(28, (p.width-indent)/2, p.width-indent-least-2))
	col := 0
	for _, r := range rows {
		if w := termwidth.Width(r[0]); w <= most {
			col = max(col, w)
		}
	}
	for _, r := range rows {
		name, text := r[0], clean(r[1])
		pad := strings.Repeat(" ", max(0, col-termwidth.Width(name))+2)
		room := p.width - indent - termwidth.Width(name) - len(pad)
		if text != "" && room < least && termwidth.Width(text) > room {
			p.exact(indent, name)
			p.line(indent+2, beside+text)
			continue
		}
		p.exact(indent, name+pad+cut(text, room))
	}
}

// field writes a label and its prose. Later lines start below the first.
func (p *page) field(label, s string) {
	for _, l := range wrap(clean(s), p.width-labelWidth, 0) {
		p.fieldExact(label, l)
		label = ""
	}
}

// fieldQuote writes a label and what someone else said.
func (p *page) fieldQuote(label, s string) {
	for _, l := range wrap(clean(s), p.width-labelWidth-len(mark), 0) {
		p.fieldExact(label, mark+l)
		label = ""
	}
}

// fieldIDs writes ids, each with its word from words, if any.
func (p *page) fieldIDs(label string, ids, words []string) {
	items := p.shown(ids)
	for i, w := range words {
		items[i] += " (" + w + ")"
	}
	for _, l := range wrapItems("", items, p.width-labelWidth) {
		p.fieldExact(label, l)
		label = ""
	}
}

// fieldNames writes up to five ids and counts the rest, with an optional
// trailing clause. It never splits inside an id.
func (p *page) fieldNames(label string, ids []string, tail string) {
	if len(ids) == 0 {
		return
	}
	const most = 4
	var parts []string
	if len(ids) <= most+1 {
		parts = p.shown(ids)
		for i := range len(parts) - 1 {
			parts[i] += ","
		}
	} else {
		parts = p.shown(ids[:most])
		for i := range most - 1 {
			parts[i] += ","
		}
		parts = append(parts, "and", fmt.Sprint(len(ids)-most), "more")
	}
	if tail != "" {
		parts[len(parts)-1] += ";"
		parts = append(parts, strings.Fields(tail)...)
	}
	for _, l := range pack("", parts, p.width-labelWidth) {
		p.fieldExact(label, l)
		label = ""
	}
}

const labelWidth = 14

func (p *page) fieldExact(label, s string) {
	if label != "" {
		label += ":"
	}
	p.exact(0, fmt.Sprintf("%-*s%s", labelWidth, label, s))
}

// escapes matches the colour and cursor codes of a terminal.
var escapes = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")

// clean makes one line of a text that anyone may have written.
func clean(s string) string {
	fields := strings.Fields(escapes.ReplaceAllString(s, ""))
	return strings.TrimSpace(printable(strings.Join(fields, " ")))
}

// printable drops what a terminal acts on instead of showing it, also the
// marks that turn the direction of a text.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		const joiner = 0x200D // part of many emoji
		if unicode.IsControl(r) || r != joiner && unicode.Is(unicode.Cf, r) || r == 0x2028 || r == 0x2029 {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

// cut shortens s to n cells and marks what is missing with "...".
func cut(s string, n int) string {
	if termwidth.Width(s) <= n {
		return s
	}
	if n <= 3 {
		return termwidth.Cut(s, n)
	}
	return strings.TrimRight(termwidth.Cut(s, n-3), " ") + "..."
}

// wrap breaks s at blanks into lines of at most n cells. With a limit, the
// last line holds the rest and is cut.
func wrap(s string, n, limit int) []string {
	var out []string
	for termwidth.Width(s) > n && len(out)+1 != limit {
		head := termwidth.Cut(s, n)
		if head == "" {
			break
		}
		if s[len(head)] != ' ' {
			if i := strings.LastIndexByte(head, ' '); i > 0 {
				head = head[:i]
			}
		}
		out = append(out, strings.TrimRight(head, " "))
		s = strings.TrimLeft(s[len(head):], " ")
	}
	return append(out, cut(s, n))
}

// tasks counts tasks in words.
func tasks(n int) string { return counted(n, "task", "tasks") }

func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// plainID matches a task id or <task>/<condition> id that a shell takes as it is.
var plainID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*(/[a-z0-9]+(-[a-z0-9]+)*)?$`)

// shell writes an id for a command line. It fails when the id holds something
// that cannot be shown, because the command would then name another task.
func shell(id string) (string, bool) {
	if plainID.MatchString(id) {
		return id, true
	}
	return "'" + strings.ReplaceAll(id, "'", `'\''`) + "'", id != "" && printable(id) == id
}

// show writes an id between other words. The name of a folder may hold
// anything, so an unusual one gets quotes, and never looks like a command.
func show(id string) string {
	s, _ := shell(id)
	return clean(s)
}

// names lists ids that fit in one line with other words, and counts the rest.
func names(ids []string) string {
	const most = 4
	ids = slices.Clone(ids)
	for i, id := range ids {
		ids[i] = show(id)
	}
	if len(ids) <= most+1 {
		return strings.Join(ids, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(ids[:most], ", "), len(ids)-most)
}

// age says how long ago t was. It fails without a time, and with one that is
// still to come, because then the clock went backwards. A minute of difference
// is normal.
func age(now, t time.Time) (string, bool) {
	d := now.Sub(t)
	if t.IsZero() || d < -time.Minute {
		return "", false
	}
	return span(d), true
}

func span(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case m < 1:
		return "under a minute"
	case m < 60:
		return fmt.Sprintf("%dm", m)
	case m < 24*60:
		return fmt.Sprintf("%dh %dm", m/60, m%60)
	}
	return fmt.Sprintf("%dd %dh", m/(24*60), m/60%24)
}
