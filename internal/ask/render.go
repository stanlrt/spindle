package ask

import (
	"fmt"
	"strings"

	"github.com/stanlrt/spindle/internal/termwidth"
)

// defaultWidth is the column width Render uses when given no positive width.
const defaultWidth = 80

// Render returns q as plain text for the human, wrapped to width columns
// (80 when width is 0 or less). Each option is indented three spaces. A
// wrapped line keeps a hanging indent under its label. Runs of whitespace
// collapse to one space; a blank line inside a field starts a new paragraph,
// shown as one empty line. Words are never split,
// so a word wider than width sits alone on its line. An open question renders
// its first lines only.
func Render(q *Question, width int) string {
	if width <= 0 {
		width = defaultWidth
	}
	var b strings.Builder
	writeField(&b, "", fmt.Sprintf("Question %s: ", q.ID), q.Question, width)
	b.WriteString("\n")
	writeField(&b, "", "", q.Context, width)
	if len(q.Options) > 0 {
		b.WriteString("\n")
	}
	for i, o := range q.Options {
		if i > 0 {
			b.WriteString("\n")
		}
		heading := o.Label
		if o.Recommended {
			heading += " (recommended)"
		}
		writeField(&b, "", fmt.Sprintf("%d. ", i+1), heading, width)
		const indent = "   "
		writeField(&b, indent, "", o.Summary, width)
		if o.Recommended {
			writeField(&b, indent, "Why: ", o.Why, width)
		}
		writeField(&b, indent, "Pros: ", joinItems(o.Pros), width)
		writeField(&b, indent, "Cons: ", joinItems(o.Cons), width)
		for _, d := range o.Consequences.dimensions() {
			if !blank(d.text) {
				writeField(&b, indent, capitalize(d.name)+": ", d.text, width)
			}
		}
	}
	return b.String()
}

// writeField writes text after label, wrapped to width. The first line starts
// with indent and label; continuation lines are indented under the label.
func writeField(b *strings.Builder, indent, label, text string, width int) {
	first := indent + label
	hang := termwidth.Width(label)
	if hang > width/3 {
		// A long label would squeeze the text into a narrow column.
		hang = min(hang, 3)
	}
	cont := indent + strings.Repeat(" ", hang)
	paras := paragraphs(text)
	if len(paras) == 0 {
		b.WriteString(strings.TrimRight(first, " ") + "\n")
		return
	}
	for i, words := range paras {
		if i > 0 {
			b.WriteString("\n")
		}
		start := cont
		if i == 0 {
			start = first
		}
		for _, line := range wrap(words, start, cont, width) {
			b.WriteString(line + "\n")
		}
	}
}

// paragraphs splits text at blank lines and returns the words of each
// non-empty paragraph.
func paragraphs(text string) [][]string {
	var out [][]string
	var cur []string
	for _, line := range strings.Split(text, "\n") {
		if blank(line) {
			if len(cur) > 0 {
				out = append(out, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, strings.Fields(line)...)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// wrap greedily fills lines with words. The first line starts with first, the
// rest with cont. A word is never split.
func wrap(words []string, first, cont string, width int) []string {
	var lines []string
	cur := first + words[0]
	for _, w := range words[1:] {
		if termwidth.Width(cur)+1+termwidth.Width(w) <= width {
			cur += " " + w
			continue
		}
		lines = append(lines, cur)
		cur = cont + w
	}
	return append(lines, cur)
}

// joinItems joins list items into one line, collapsing whitespace inside
// each item and skipping blank items.
func joinItems(items []string) string {
	var parts []string
	for _, s := range items {
		if f := strings.Fields(s); len(f) > 0 {
			parts = append(parts, strings.Join(f, " "))
		}
	}
	return strings.Join(parts, "; ")
}

// capitalize upper-cases the first letter of s.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
