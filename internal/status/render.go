package status

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/termwidth"
)

// clock is the time source for "min ago" in RenderBrief. Tests replace it.
var clock = time.Now

// LineEnv is what the statusline depends on besides the snapshot. Width is
// the terminal columns; 0 means unknown, which is the narrow tier. Frame
// picks the spinner frame; glyphs.spin reduces it modulo the frame count.
type LineEnv struct {
	Width int
	ASCII bool
	Color bool
	Frame int
}

// LineEnvFor reads COLUMNS, SPINDLE_ASCII, TERM and NO_COLOR through lookup,
// and sets Frame from the clock. tty says whether stdout is a terminal;
// colour needs one.
func LineEnvFor(lookup func(string) (string, bool), tty bool) LineEnv {
	var e LineEnv
	if v, ok := lookup("COLUMNS"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			e.Width = n
		}
	}
	if v, _ := lookup("SPINDLE_ASCII"); v == "1" {
		e.ASCII = true
	}
	if v, _ := lookup("TERM"); v == "linux" || v == "dumb" {
		e.ASCII = true
	}
	_, noColor := lookup("NO_COLOR")
	e.Color = tty && !noColor
	e.Frame = int(clock().Unix())
	return e
}

type tier int

const (
	tierNarrow tier = iota
	tierMedium
	tierWide
)

func tierOf(width int) tier {
	switch {
	case width >= 120:
		return tierWide
	case width >= 80:
		return tierMedium
	default:
		return tierNarrow
	}
}

// glyphs is the symbol set. The batch and next prefixes keep their space.
type glyphs struct {
	frames                                       []string
	filled, empty, batch, next, agent, job, none string
	sep, needs, late, queued, done, abandoned    string
	ascii                                        bool
}

func glyphSet(ascii bool) glyphs {
	if ascii {
		return glyphs{frames: []string{"|", "/", "-", `\`}, filled: "#", empty: "-", batch: "# ", next: "> ",
			agent: "*", job: "%", none: "o", sep: "|", needs: "!", late: "~", queued: "=", done: "+", abandoned: "x", ascii: true}
	}
	return glyphs{frames: []string{"◐", "◓", "◑", "◒"}, filled: "▰", empty: "▱", batch: "◆ ", next: "→ ",
		agent: "●", job: "■", none: "○", sep: "·", needs: "◉", late: "⧗", queued: "⏵⏵", done: "✓", abandoned: "✕"}
}

// spin is the spinner glyph for frame.
func (g glyphs) spin(frame int) string {
	n := len(g.frames)
	return g.frames[((frame%n)+n)%n]
}

// ANSI colour codes. A coloured part is code + text + ansiReset.
const (
	ansiRed       = "\x1b[31m"
	ansiGreen     = "\x1b[32m"
	ansiYellow    = "\x1b[33m"
	ansiBlue      = "\x1b[34m"
	ansiMagenta   = "\x1b[35m"
	ansiCyan      = "\x1b[36m"
	ansiGrey      = "\x1b[90m"
	ansiDim       = "\x1b[2m"
	ansiBoldGreen = "\x1b[1;32m"
	ansiReset     = "\x1b[0m"
)

// seg is a run of text in one colour; an empty code leaves it plain.
type seg struct{ text, code string }

// line is a statusline in segments. Its fit is measured on the plain text;
// the colour codes come last.
type line []seg

func (l line) plain() string {
	var b strings.Builder
	for _, s := range l {
		b.WriteString(s.text)
	}
	return b.String()
}

// paint adds the colour codes when on is set.
func (l line) paint(on bool) string {
	var b strings.Builder
	for _, s := range l {
		if on && s.code != "" && s.text != "" {
			b.WriteString(s.code + s.text + ansiReset)
		} else {
			b.WriteString(s.text)
		}
	}
	return b.String()
}

// cut keeps the first n cells of l, colour included.
func (l line) cut(n int) line {
	var out line
	for _, s := range l {
		if n <= 0 {
			break
		}
		if w := termwidth.Width(s.text); w <= n {
			out = append(out, s)
			n -= w
			continue
		}
		out = append(out, seg{cutRunes(s.text, n), s.code})
		break
	}
	return out
}

// fit cuts l to width, ending with "..." when it can. A width of 0 means no
// limit.
func (l line) fit(width int) line {
	if l.fits(width) {
		return l
	}
	if width > 3 {
		return append(l.cut(width-3), seg{"...", ""})
	}
	return l.cut(width)
}

// fits reports whether l fits in width columns. A width of 0 means no limit.
func (l line) fits(width int) bool {
	return width <= 0 || termwidth.Width(l.plain()) <= width
}

// joinLine joins parts with sep.
func joinLine(parts []line, sep line) line {
	var out line
	for i, p := range parts {
		if i > 0 {
			out = append(out, sep...)
		}
		out = append(out, p...)
	}
	return out
}

// RenderLine formats s as the statusline for env (spec §3.9, statusline
// layout). It is "" outside a run: nil, inactive, or inactive without the
// finished phase. An alert replaces the normal line. Width is measured in
// runes; the output never holds a newline and never exceeds a known width.
func RenderLine(s *Snapshot, env LineEnv) string {
	if s == nil {
		return ""
	}
	t := tierOf(env.Width)
	g := glyphSet(env.ASCII)
	if !s.Active {
		if s.Phase != string(graph.RunFinished) {
			return ""
		}
		glyph, word, code := g.done, "spindle done", ansiBoldGreen
		if s.Outcome == string(model.StatusAbandoned) {
			glyph, word, code = g.abandoned, "spindle abandoned", ansiGrey
		}
		if t == tierNarrow {
			word = strings.TrimPrefix(word, "spindle ")
		}
		return line{{capRunes(glyph+" "+word, env.Width), code}}.paint(env.Color)
	}
	if s.Alert != nil {
		text, color := alertLine(s.Alert, t, g, env.Width)
		return line{{text, color}}.paint(env.Color)
	}
	return normalLine(s, t, g, env)
}

// normalLine is the spinner, the bar (wide and medium), the percent, the
// agent and job glyphs and, when there is room, batch, next step and cost.
// Drop order: cost, next step, batch, bar. The fit is checked on plain text,
// then the colour is added.
func normalLine(s *Snapshot, t tier, g glyphs, env LineEnv) string {
	running := runningLine(s, t, g)
	var batch, next, cost line
	if t != tierNarrow {
		if s.Batch != "" {
			text := g.batch + "b" + s.Batch
			if t == tierWide {
				text = g.batch + "batch " + s.Batch
			}
			batch = line{{text, ansiBlue}}
		}
		if len(s.Next) > 0 {
			next = line{{g.next + friendly(s.Next[0], t == tierWide), ansiDim}}
		}
	}
	if t == tierWide && s.CostUSD != nil {
		text := fmt.Sprintf("$%.2f", *s.CostUSD)
		if s.CostEstimated {
			text += "~"
		}
		if s.CostPartial {
			text += "+"
		}
		cost = line{{text, ansiMagenta}}
	}
	sep := line{{" ", ""}, {g.sep, ansiGrey}, {" ", ""}}
	if t == tierNarrow {
		sep = line{{" ", ""}}
	}
	var out line
	// stage n drops the first n of: cost, next, batch, bar.
	for stage := 0; stage <= 4; stage++ {
		parts := []line{headLine(s, t, g, env.Frame, stage < 4)}
		if batch != nil && stage < 3 {
			parts = append(parts, batch)
		}
		parts = append(parts, running)
		if next != nil && stage < 2 {
			parts = append(parts, next)
		}
		if cost != nil && stage < 1 {
			parts = append(parts, cost)
		}
		out = joinLine(parts, sep)
		if out.fits(env.Width) {
			return out.paint(env.Color)
		}
	}
	return out.fit(env.Width).paint(env.Color)
}

// headLine is the spinner, the bar when bar is set and the tier has one, and
// the percent. Wide: "◐ spindle ▰▰▰▰▰▰▰▰▱▱ 82%"; medium: "◐ ▰▰▰▰▱ 82%";
// narrow: "◐ 82%".
func headLine(s *Snapshot, t tier, g glyphs, frame int, bar bool) line {
	pc := percentCode(s.Percent)
	pct := seg{fmt.Sprintf("%d%%", s.Percent), pc}
	l := line{{g.spin(frame), ansiCyan}}
	cells := barCellsMedium
	switch t {
	case tierNarrow:
		return append(l, seg{" ", ""}, pct)
	case tierWide:
		l = append(l, seg{" spindle ", ""})
		cells = barCellsWide
	case tierMedium:
		l = append(l, seg{" ", ""})
	}
	if bar {
		n := min(max((s.Percent*cells+50)/100, 0), cells)
		l = append(l, seg{strings.Repeat(g.filled, n), pc}, seg{strings.Repeat(g.empty, cells-n), ansiGrey}, seg{" ", ""})
	}
	return append(l, pct)
}

// percentCode colours the bar and the percent: grey below 25, cyan to 89,
// green from 90.
func percentCode(p int) string {
	switch {
	case p >= 90:
		return ansiGreen
	case p >= 25:
		return ansiCyan
	default:
		return ansiGrey
	}
}

// Bar widths in cells: wide and medium tiers. Narrow has no bar.
const (
	barCellsWide   = 10
	barCellsMedium = 5
)

// maxRepeatGlyphs is the most glyphs a kind repeats before it shows a count.
const maxRepeatGlyphs = 5

// runningLine is the agent glyph repeated per agent, then the job glyph
// repeated per job, when a kind has 1 to 5 and the tier is not narrow.
// Otherwise a kind is its glyph and count. When either kind is a count, the
// kinds join with one space at every tier; otherwise they join with none.
// "○" when nothing runs.
func runningLine(s *Snapshot, t tier, g glyphs) line {
	jobs := 0
	for _, id := range s.Running {
		if slices.Contains(s.Jobs, id) {
			jobs++
		}
	}
	agents := len(s.Running) - jobs
	if agents+jobs == 0 {
		return line{{g.none, ansiGrey}}
	}
	kinds := []struct {
		n           int
		glyph, code string
	}{{agents, g.agent, ansiGreen}, {jobs, g.job, ansiYellow}}
	counted := t == tierNarrow || agents > maxRepeatGlyphs || jobs > maxRepeatGlyphs
	var l line
	for _, k := range kinds {
		if k.n == 0 {
			continue
		}
		text := strings.Repeat(k.glyph, k.n)
		if t == tierNarrow || k.n > maxRepeatGlyphs {
			text = k.glyph + strconv.Itoa(k.n)
		}
		if counted && len(l) > 0 {
			l = append(l, seg{" ", ""})
		}
		l = append(l, seg{text, k.code})
	}
	return l
}

// alertLine is the alert form of the line and its colour ("" for none).
// Narrow shows the short form without the reason; the other tiers show the
// long form with the reason collapsed to one line.
func alertLine(a *Alert, t tier, g glyphs, width int) (string, string) {
	var glyph, long, short, color string
	switch a.Kind {
	case graph.AlertNeedsYou:
		glyph, long, short, color = g.needs, "spindle needs you", "needs you", ansiRed
	case graph.AlertLate:
		glyph, long, short, color = g.late, "chase", "late", ansiYellow
	case graph.AlertQueued:
		glyph, long, short, color = g.queued, "queued", friendly(a.Step, false), ansiYellow
	case graph.AlertIdle:
		glyph, long, short, color = g.late, "idle", "idle", ansiYellow
	default:
		long, short = ascii(a.Kind), ascii(a.Kind)
	}
	if t == tierNarrow {
		return fitAlert(glyph, short, "", width), color
	}
	reason := oneLine(a.Reason)
	if g.ascii {
		reason = ascii(reason)
	}
	return fitAlert(glyph, long, reason, width), color
}

// fitAlert is "<glyph> <label>[: <reason>]", cut to width with "..." on the
// reason first.
func fitAlert(glyph, label, reason string, width int) string {
	head := label
	if glyph != "" {
		head = glyph + " " + label
	}
	text := head
	if reason != "" {
		text += ": " + reason
	}
	if width <= 0 || termwidth.Width(text) <= width {
		return text
	}
	if reason != "" {
		if room := width - termwidth.Width(head+": ") - 3; room >= 1 {
			return head + ": " + cutRunes(reason, room) + "..."
		}
	}
	return capRunes(text, width)
}

// friendly shows a task step id as "review task 11" (wide) or "review 11".
// Other ids pass through, ASCII only.
func friendly(id string, wide bool) string {
	id = ascii(id)
	rest, ok := strings.CutPrefix(id, graph.TaskPrefix)
	if !ok {
		return id
	}
	n, step, ok := strings.Cut(rest, "/")
	if !ok || n == "" || step == "" {
		return id
	}
	if wide {
		return step + " task " + n
	}
	return step + " " + n
}

// capRunes cuts s to width cells, ending with "..." when it can. A width
// of 0 means no limit.
func capRunes(s string, width int) string {
	return line{{s, ""}}.fit(width).plain()
}

func cutRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	return termwidth.Cut(s, n)
}

// RenderBrief formats s as the digest of at most seven lines. Line two lists
// the commits after since; a zero since gives the step count. A finished run
// prints only its first line, with the outcome in place of the phase. It is
// "" when s is nil.
func RenderBrief(s *Snapshot, evs []state.LedgerEvent, since time.Time) string {
	if s == nil {
		return ""
	}
	finished := !s.Active
	where := s.Phase
	if finished {
		where = "finished: " + orUnknown(s.Outcome)
	} else if s.Batch != "" {
		where += ", batch " + s.Batch
	}
	lines := []string{fmt.Sprintf("spindle run %s: %d%% (%d/%d steps, %s)", s.Run, s.Percent, s.Done, s.Total, where)}
	if finished {
		return strings.Join(lines, "\n")
	}

	if since.IsZero() {
		lines = append(lines, fmt.Sprintf("done: %d of %d steps", s.Done, s.Total))
	} else {
		lines = append(lines, fmt.Sprintf("done since %s: %s", since.Format(time.RFC3339), doneList(evs, since)))
	}
	lines = append(lines, "running: "+capIDs(s.Running))
	lines = append(lines, "next: "+capIDs(s.Next))
	if a := s.Alert; a != nil {
		b := fmt.Sprintf("blockers: %s %s", ascii(a.Kind), ascii(a.Step))
		if r := oneLine(a.Reason); r != "" {
			b += ": " + capBytes(ascii(r), 100)
		}
		lines = append(lines, b)
	} else {
		lines = append(lines, "blockers: none")
	}
	if s.CostUSD == nil {
		lines = append(lines, "cost so far: unpriced")
	} else {
		c := fmt.Sprintf("cost so far: $%.2f", *s.CostUSD)
		if s.CostEstimated {
			c += " (estimated)"
		}
		if s.CostPartial {
			c += " (partial: some steps unpriced)"
		}
		lines = append(lines, c)
	}
	ago := max(int(clock().Sub(s.Updated).Minutes()), 0)
	lines = append(lines, fmt.Sprintf("updated: %s (%d min ago)", s.Updated.UTC().Format(time.RFC3339), ago))
	return strings.Join(lines, "\n")
}

// doneList lists the task ids of commit events after since.
func doneList(evs []state.LedgerEvent, since time.Time) string {
	var ids []string
	for _, ev := range evs {
		if ev.Kind == state.KindCommit && ev.Time.After(since) {
			ids = append(ids, string(ev.Task))
		}
	}
	return capIDs(ids)
}

// capIDs joins at most ten ids, then "+N" for the rest. "none" when empty.
func capIDs(ids []string) string {
	const limit = 10
	if len(ids) == 0 {
		return "none"
	}
	shown := ids
	if len(shown) > limit {
		shown = shown[:limit]
	}
	clean := make([]string, len(shown))
	for i, id := range shown {
		clean[i] = ascii(id)
	}
	out := strings.Join(clean, ", ")
	if rest := len(ids) - len(shown); rest > 0 {
		out += fmt.Sprintf(", +%d", rest)
	}
	return out
}

// oneLine collapses every run of whitespace to one space.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// capBytes cuts s to at most n bytes, ending with "..." when it can.
func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

// ascii keeps printable ASCII and replaces every other byte with '?'.
func ascii(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 0x20 && c < 0x7f {
			b.WriteByte(c)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
