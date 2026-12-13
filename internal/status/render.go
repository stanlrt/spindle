package status

import (
	"fmt"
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
// the terminal columns; 0 means unknown, which is the narrow tier.
type LineEnv struct {
	Width int
	ASCII bool
	Color bool
}

// LineEnvFor reads COLUMNS, SPINDLE_ASCII, TERM and NO_COLOR through lookup.
// tty says whether stdout is a terminal; colour needs one.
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

type glyphs struct {
	run, count, sep, needs, late, queued, done, abandoned string
	ascii                                                 bool
}

func glyphSet(ascii bool) glyphs {
	if ascii {
		return glyphs{run: "*", count: ">", sep: "|", needs: "!", late: "~", queued: "=", done: "+", abandoned: "x", ascii: true}
	}
	return glyphs{run: "⟳", count: "▶", sep: "·", needs: "⚠", late: "⌛", queued: "⏸", done: "✓", abandoned: "✗"}
}

// ANSI colour codes, used on alert lines only.
const (
	ansiRed    = "\x1b[31m"
	ansiYellow = "\x1b[33m"
	ansiReset  = "\x1b[0m"
)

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
		glyph, word := g.done, "spindle done"
		if s.Outcome == string(model.StatusAbandoned) {
			glyph, word = g.abandoned, "spindle abandoned"
		}
		if t == tierNarrow {
			word = strings.TrimPrefix(word, "spindle ")
		}
		return capRunes(glyph+" "+word, env.Width)
	}
	if s.Alert != nil {
		line, color := alertLine(s.Alert, t, g, env.Width)
		if env.Color && color != "" {
			return color + line + ansiReset
		}
		return line
	}
	return normalLine(s, t, g, env.Width)
}

// normalLine is the percent, running count and, when there is room, batch,
// next step and cost. Drop order: cost, next step, batch.
func normalLine(s *Snapshot, t tier, g glyphs, width int) string {
	pct := fmt.Sprintf("%d%%", s.Percent)
	if t == tierNarrow {
		return capRunes(g.run+" "+pct+" "+g.count+strconv.Itoa(len(s.Running)), width)
	}
	head := g.run + " " + pct
	running := g.count + strconv.Itoa(len(s.Running))
	if t == tierWide {
		head = g.run + " spindle " + pct
		running = strconv.Itoa(len(s.Running)) + " running"
	}
	batch := ""
	if s.Batch != "" {
		batch = "b" + s.Batch
		if t == tierWide {
			batch = "batch " + s.Batch
		}
	}
	next := ""
	if len(s.Next) > 0 {
		next = "next: " + friendly(s.Next[0], t == tierWide)
	}
	cost := ""
	if t == tierWide && s.CostUSD != nil {
		cost = fmt.Sprintf("$%.2f", *s.CostUSD)
		if s.CostEstimated {
			cost += "~"
		}
		if s.CostPartial {
			cost += "+"
		}
	}
	// (batch, next, cost) kept, in drop order.
	states := [][3]bool{{true, true, true}, {true, true, false}, {true, false, false}, {false, false, false}}
	var line string
	for _, keep := range states {
		parts := []string{head}
		if keep[0] && batch != "" {
			parts = append(parts, batch)
		}
		parts = append(parts, running)
		if keep[1] && next != "" {
			parts = append(parts, next)
		}
		if keep[2] && cost != "" {
			parts = append(parts, cost)
		}
		line = strings.Join(parts, " "+g.sep+" ")
		if width <= 0 || termwidth.Width(line) <= width {
			return line
		}
	}
	return capRunes(line, width)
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
	line := head
	if reason != "" {
		line += ": " + reason
	}
	if width <= 0 || termwidth.Width(line) <= width {
		return line
	}
	if reason != "" {
		if room := width - termwidth.Width(head+": ") - 3; room >= 1 {
			return head + ": " + cutRunes(reason, room) + "..."
		}
	}
	return capRunes(line, width)
}

// friendly shows a task step id as "review task 11" (wide) or "review 11".
// Other ids pass through, ASCII only.
func friendly(id string, wide bool) string {
	id = ascii(id)
	rest, ok := strings.CutPrefix(id, "task-")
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

// capRunes cuts s to width runes, ending with "..." when it can. A width
// of 0 means no limit.
func capRunes(s string, width int) string {
	if width <= 0 || termwidth.Width(s) <= width {
		return s
	}
	if width > 3 {
		return cutRunes(s, width-3) + "..."
	}
	return cutRunes(s, width)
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
