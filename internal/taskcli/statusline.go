package taskcli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/metrics"
	"github.com/stanlrt/spindle/internal/termwidth"
)

const (
	statuslineLocalTimeout  = 500 * time.Millisecond
	tasksRelDir             = "docs/spindle/tasks"
	maxLocalOpenTaskEntries = 2000
	maxStatuslineMetricsCap = 4 << 20 // 4 MiB local read bound for statusline metrics.jsonl

	// defaultAlertWidth caps alert lines when COLUMNS is unset (Width <= 0)
	// so long blocked reasons never overflow harness statuslines.
	defaultAlertWidth = 100

	// Bar widths in cells: wide and medium tiers. Narrow has no bar.
	barCellsWide   = 10
	barCellsMedium = 5

	// maxRepeatGlyphs is the most glyphs a kind repeats before showing a count.
	maxRepeatGlyphs = 5
)

// statuslineClock is the time source for spinner frame selection. Tests replace it.
var statuslineClock = time.Now

// ANSI colour codes. A coloured segment is code + text + ansiReset.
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

// statuslineEnv holds environment-derived rendering controls.
type statuslineEnv struct {
	Width int
	ASCII bool
	Color bool
	Frame int
}

func statuslineEnvFor(lookup func(string) (string, bool)) statuslineEnv {
	e := statuslineEnv{
		Color: true,
		Frame: int(statuslineClock().Unix()),
	}
	if lookup == nil {
		return e
	}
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
		if v == "dumb" {
			e.Color = false
		}
	}
	if v, ok := lookup("NO_COLOR"); ok && v != "" {
		e.Color = false
	}
	return e
}

type statusTier int

const (
	tierNarrow statusTier = iota
	tierMedium
	tierWide
)

// tierOf maps terminal width to layout tier. Unknown/unset width (<= 0) uses
// medium so harness statuslines that do not export COLUMNS still render the
// rich bar and symbols by default.
func tierOf(width int) statusTier {
	switch {
	case width >= 120:
		return tierWide
	case width <= 0 || width >= 80:
		return tierMedium
	default:
		return tierNarrow
	}
}

type statusGlyphs struct {
	frames []string
	filled string
	empty  string
	agent  string
	job    string
	review string
	done   string
	queued string
	none   string
	needs  string
	sep    string
	next   string
	dash   string
	ascii  bool
}

func statusGlyphSet(ascii bool) statusGlyphs {
	if ascii {
		return statusGlyphs{
			frames: []string{"|", "/", "-", `\`},
			filled: "#",
			empty:  "-",
			agent:  "*",
			job:    "%",
			review: "#",
			done:   "+",
			queued: "=",
			none:   "o",
			needs:  "!",
			sep:    "|",
			next:   "> ",
			dash:   " - ",
			ascii:  true,
		}
	}
	return statusGlyphs{
		frames: []string{"◐", "◓", "◑", "◒"},
		filled: "▰",
		empty:  "▱",
		agent:  "●",
		job:    "■",
		review: "◆",
		done:   "✓",
		queued: "⏵⏵",
		none:   "○",
		needs:  "◉",
		sep:    "·",
		next:   "→ ",
		dash:   " — ",
	}
}

func (g statusGlyphs) spin(frame int) string {
	n := len(g.frames)
	return g.frames[((frame%n)+n)%n]
}

// statusSeg is a run of text in one colour; an empty code leaves it plain.
type statusSeg struct{ text, code string }

// statusLine is a statusline in segments. Fit is measured on plain text;
// colour codes are applied last.
type statusLine []statusSeg

func (l statusLine) plain() string {
	var b strings.Builder
	for _, s := range l {
		b.WriteString(s.text)
	}
	return b.String()
}

func (l statusLine) paint(on bool) string {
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

func (l statusLine) cut(n int) statusLine {
	var out statusLine
	for _, s := range l {
		if n <= 0 {
			break
		}
		if w := termwidth.Width(s.text); w <= n {
			out = append(out, s)
			n -= w
			continue
		}
		out = append(out, statusSeg{cutRunes(s.text, n), s.code})
		break
	}
	return out
}

func (l statusLine) fits(width int) bool {
	return width <= 0 || termwidth.Width(l.plain()) <= width
}

func (l statusLine) fit(width int) statusLine {
	if l.fits(width) {
		return l
	}
	if width > 3 {
		return append(l.cut(width-3), statusSeg{"...", ""})
	}
	return l.cut(width)
}

func joinStatusLine(parts []statusLine, sep statusLine) statusLine {
	var out statusLine
	for i, p := range parts {
		if i > 0 {
			out = append(out, sep...)
		}
		out = append(out, p...)
	}
	return out
}

// StatuslineSegment renders a compact, local-only one-line statusline segment
// for a task-graph repository (zero network or git-fetch calls). It returns ""
// when dir is not inside a git repository configured with .spindle.toml.
func StatuslineSegment(ctx context.Context, dir string, lookup func(string) (string, bool)) string {
	if dir == "" {
		return ""
	}
	repo, err := gitx.Open(dir)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(repo.Root, dispatch.ControlFile)); err != nil {
		return ""
	}
	env := statuslineEnvFor(lookup)
	if ctx == nil {
		ctx = context.Background()
	}
	localCtx, cancel := context.WithTimeout(ctx, statuslineLocalTimeout)
	defer cancel()
	commonDir, err := repo.Git(localCtx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || commonDir == "" {
		return renderReadyLine(tierOf(env.Width), statusGlyphSet(env.ASCII), env)
	}
	now := statuslineClock()
	storeDir := filepath.Join(commonDir, "spindle")
	store := lifecycle.Open(storeDir, lifecycle.DefaultLimits(), statuslineClock)
	records, recErr := store.Records()
	unreadable := countUnreadableErrors(recErr)
	openTasks := localOpenTasks(localCtx, repo.Root)
	summary := summarizeTaskGraph(records, openTasks, unreadable, now)
	if tierOf(env.Width) == tierWide && len(summary.activeTaskIDs) > 0 {
		summary.costText = localActiveWaveCost(localCtx, storeDir, summary.activeTaskIDs)
	}
	return renderTaskGraphStatusline(summary, env)
}

func isRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// localOpenTasks scans docs/spindle/tasks/ using bounded local filesystem calls
// only, returning the IDs of task directories that contain regular task.toml
// and spec.md files (ignoring stubs, symlinks, and stray folders).
func localOpenTasks(ctx context.Context, repoRoot string) []string {
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	tasksDir := filepath.Join(repoRoot, tasksRelDir)
	f, err := os.Open(tasksDir)
	if err != nil {
		return nil
	}
	defer f.Close()

	entries, err := f.ReadDir(maxLocalOpenTaskEntries)
	if err != nil && !errors.Is(err, io.EOF) && len(entries) == 0 {
		return nil
	}
	var ids []string
	for _, e := range entries {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(tasksDir, e.Name())
		if !isRegularFile(filepath.Join(dir, "task.toml")) || !isRegularFile(filepath.Join(dir, "spec.md")) {
			continue
		}
		ids = append(ids, e.Name())
	}
	return ids
}

func countUnreadableErrors(err error) int {
	if err == nil {
		return 0
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		n := 0
		for _, e := range joined.Unwrap() {
			var u *lifecycle.UnreadableError
			if errors.As(e, &u) {
				n++
			}
		}
		return n
	}
	var u *lifecycle.UnreadableError
	if errors.As(err, &u) {
		return 1
	}
	return 0
}

type taskGraphSummary struct {
	starting         int
	building         int
	checking         int
	reviewing        int
	mergeReady       int
	mergeReadyActive int
	merging          int
	blocked          int
	unreadable       int
	queued           int
	percent          int
	blockedRecs      []lifecycle.Record
	focus            *lifecycle.Record
	activeTaskIDs    map[string]bool
	costText         string
}

func stateWeight(s lifecycle.State) (int, bool) {
	switch s {
	case lifecycle.Planned:
		return 0, true
	case lifecycle.Starting:
		return 10, true
	case lifecycle.Building:
		return 35, true
	case lifecycle.Checking:
		return 65, true
	case lifecycle.Reviewing:
		return 80, true
	case lifecycle.MergeReady, lifecycle.Merging:
		return 95, true
	case lifecycle.Blocked, lifecycle.Done, lifecycle.Cancelled:
		return 0, false
	default:
		return 0, false
	}
}

func recordWeight(r lifecycle.Record) int {
	if r.State == lifecycle.Blocked {
		if w, ok := stateWeight(r.BlockedIn); ok {
			return w
		}
		return 50
	}
	w, _ := stateWeight(r.State)
	return w
}

// isActiveMergeReady reports whether a MergeReady task is actively executing
// background work (holding a landing lane, publishing/withdrawing a candidate,
// or waiting on a scheduled retry) rather than waiting passively for a human.
func isActiveMergeReady(r lifecycle.Record, now time.Time) bool {
	if r.Lane {
		return true
	}
	if _, ok := r.Effect(lifecycle.Publish); ok {
		return true
	}
	if _, ok := r.Effect(lifecycle.Withdraw); ok {
		return true
	}
	if !r.RetryAfter.IsZero() && r.RetryAfter.After(now) {
		return true
	}
	return false
}

func finalAttentionReason(r lifecycle.Record) string {
	var parts []string
	if r.Kept != "" {
		parts = append(parts, "cleanup left "+r.Kept)
	}
	if undelivered := r.Undelivered(); len(undelivered) > 0 {
		if text := strings.TrimSpace(undelivered[0].Text); text != "" {
			parts = append(parts, "undelivered correction: "+text)
		} else {
			parts = append(parts, "undelivered correction")
		}
	}
	return strings.Join(parts, "; ")
}

func focusPriority(s lifecycle.State) int {
	switch s {
	case lifecycle.Reviewing:
		return 1
	case lifecycle.Checking:
		return 2
	case lifecycle.Building:
		return 3
	case lifecycle.Merging:
		return 4
	case lifecycle.MergeReady:
		return 5
	case lifecycle.Starting:
		return 6
	case lifecycle.Planned, lifecycle.Blocked, lifecycle.Done, lifecycle.Cancelled:
		return 99
	default:
		return 99
	}
}

func betterFocus(a, b lifecycle.Record) bool {
	pa, pb := focusPriority(a.State), focusPriority(b.State)
	if pa != pb {
		return pa < pb
	}
	return a.Task < b.Task
}

func phaseLabel(s lifecycle.State) string {
	switch s {
	case lifecycle.MergeReady:
		return "merge-ready"
	case lifecycle.Planned, lifecycle.Starting, lifecycle.Building, lifecycle.Checking,
		lifecycle.Reviewing, lifecycle.Merging, lifecycle.Blocked, lifecycle.Done, lifecycle.Cancelled:
		return string(s)
	default:
		return string(s)
	}
}

func summarizeTaskGraph(records []lifecycle.Record, openTaskIDs []string, unreadable int, now time.Time) taskGraphSummary {
	var s taskGraphSummary
	s.unreadable = unreadable

	seen := make(map[string]bool, len(records)+len(openTaskIDs))
	weightSum, weightCount := 0, 0

	considerFocus := func(r lifecycle.Record) {
		if s.focus == nil || betterFocus(r, *s.focus) {
			cp := r
			s.focus = &cp
		}
	}

	for _, r := range records {
		if r.State.Final() {
			// Stale Done/Cancelled records neither count toward active wave
			// progress nor suppress open in-tree tasks in seen. Surface them as
			// needing attention only when cleanup left something behind or a
			// correction went undelivered.
			if reason := finalAttentionReason(r); reason != "" {
				cp := r
				cp.Reason = reason
				s.blocked++
				s.blockedRecs = append(s.blockedRecs, cp)
			}
			continue
		}
		if r.Task != "" {
			seen[r.Task] = true
		}
		switch r.State {
		case lifecycle.Planned:
			s.queued++
			weightCount++
		case lifecycle.Starting:
			s.starting++
			weightSum += recordWeight(r)
			weightCount++
			considerFocus(r)
		case lifecycle.Building:
			s.building++
			weightSum += recordWeight(r)
			weightCount++
			considerFocus(r)
		case lifecycle.Checking:
			s.checking++
			weightSum += recordWeight(r)
			weightCount++
			considerFocus(r)
		case lifecycle.Reviewing:
			s.reviewing++
			weightSum += recordWeight(r)
			weightCount++
			considerFocus(r)
		case lifecycle.MergeReady:
			s.mergeReady++
			if isActiveMergeReady(r, now) {
				s.mergeReadyActive++
			}
			weightSum += recordWeight(r)
			weightCount++
			considerFocus(r)
		case lifecycle.Merging:
			s.merging++
			weightSum += recordWeight(r)
			weightCount++
			considerFocus(r)
		case lifecycle.Blocked:
			s.blocked++
			s.blockedRecs = append(s.blockedRecs, r)
			weightSum += recordWeight(r)
			weightCount++
		case lifecycle.Done, lifecycle.Cancelled:
		}
	}

	for _, id := range openTaskIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		s.queued++
		weightCount++
	}

	slices.SortFunc(s.blockedRecs, func(a, b lifecycle.Record) int {
		return cmp.Compare(a.Task, b.Task)
	})

	if weightCount > 0 {
		s.percent = min(max((weightSum+weightCount/2)/weightCount, 0), 100)
	}
	s.activeTaskIDs = seen
	return s
}

// localActiveWaveCost reads <storeDir>/metrics.jsonl locally (bounded and
// fail-open, zero network or git calls) and formats the combined USD cost for
// tasks in activeTasks. Returns "" when no priced cost is present.
func localActiveWaveCost(ctx context.Context, storeDir string, activeTasks map[string]bool) string {
	if (ctx != nil && ctx.Err() != nil) || storeDir == "" || len(activeTasks) == 0 {
		return ""
	}
	f, err := os.Open(metrics.Path(storeDir))
	if err != nil {
		return ""
	}
	defer f.Close()

	var matched []metrics.Entry
	br := bufio.NewReader(io.LimitReader(f, maxStatuslineMetricsCap))
	for {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		chunk, rerr := br.ReadBytes('\n')
		line := bytes.TrimSpace(chunk)
		if len(line) > 0 {
			var e metrics.Entry
			if json.Unmarshal(line, &e) == nil && activeTasks[e.Task] {
				matched = append(matched, e)
			}
		}
		if rerr != nil {
			break
		}
	}
	if len(matched) == 0 {
		return ""
	}
	sum := metrics.Summarize(matched)
	if sum.CostUSD == nil {
		return ""
	}
	return metrics.FormatCost(sum.CostUSD, sum.CostEstimated, sum.CostPartial)
}

func renderTaskGraphStatusline(s taskGraphSummary, env statuslineEnv) string {
	t := tierOf(env.Width)
	g := statusGlyphSet(env.ASCII)

	working := s.starting + s.building + s.checking + s.reviewing + s.merging + s.mergeReadyActive
	needsYou := s.blocked + s.unreadable

	if needsYou > 0 && working == 0 {
		return renderNeedsYouLine(s, t, g, env)
	}
	if working > 0 || s.mergeReady > 0 {
		return renderActiveLine(s, t, g, env, working > 0)
	}
	if s.queued > 0 {
		return renderQueuedLine(s.queued, t, g, env)
	}
	return renderReadyLine(t, g, env)
}

func renderReadyLine(t statusTier, g statusGlyphs, env statuslineEnv) string {
	word := "spindle ready"
	if t == tierNarrow {
		word = "ready"
	}
	return statusLine{{capRunes(g.none+" "+word, env.Width), ansiGrey}}.paint(env.Color)
}

func renderQueuedLine(queued int, t statusTier, g statusGlyphs, env statuslineEnv) string {
	compact := statusLine{
		{g.queued, ansiDim},
		{fmt.Sprintf(" %d queued", queued), ansiYellow},
	}
	if t == tierNarrow {
		return compact.fit(env.Width).paint(env.Color)
	}
	full := statusLine{
		{g.queued, ansiDim},
		{" spindle ", ansiDim},
		{g.sep, ansiGrey},
		{fmt.Sprintf(" %d queued", queued), ansiYellow},
	}
	if full.fits(env.Width) {
		return full.paint(env.Color)
	}
	return compact.fit(env.Width).paint(env.Color)
}

func renderNeedsYouLine(s taskGraphSummary, t statusTier, g statusGlyphs, env statuslineEnv) string {
	alertWidth := env.Width
	if alertWidth <= 0 {
		alertWidth = defaultAlertWidth
	}
	total := s.blocked + s.unreadable
	if t == tierNarrow {
		label := "needs you"
		if total > 1 {
			label = fmt.Sprintf("needs you (%d)", total)
		}
		text := fitAlert(g.needs, label, "", alertWidth)
		return statusLine{{text, ansiRed}}.paint(env.Color)
	}

	if len(s.blockedRecs) == 0 {
		unit := "record"
		if s.unreadable > 1 {
			unit = "records"
		}
		detail := fmt.Sprintf("%d unreadable task %s", s.unreadable, unit)
		text := fitAlert(g.needs, "spindle needs you", detail, alertWidth)
		return statusLine{{text, ansiRed}}.paint(env.Color)
	}

	label := "spindle needs you"
	if total > 1 {
		label = fmt.Sprintf("spindle needs you (%d tasks)", total)
	}

	first := s.blockedRecs[0]
	firstID := sanitizeText(first.Task, g.ascii)
	firstReason := sanitizeText(first.Reason, g.ascii)

	var detail string
	switch {
	case firstReason != "":
		if firstID != "" {
			detail = firstID + g.dash + firstReason
		} else {
			detail = firstReason
		}
	case total == 1:
		detail = firstID
	default:
		var items []string
		for _, r := range s.blockedRecs {
			if id := sanitizeText(r.Task, g.ascii); id != "" {
				items = append(items, id)
			}
		}
		if s.unreadable > 0 {
			items = append(items, fmt.Sprintf("%d unreadable", s.unreadable))
		}
		detail = strings.Join(items, ", ")
	}

	text := fitAlert(g.needs, label, detail, alertWidth)
	return statusLine{{text, ansiRed}}.paint(env.Color)
}

func renderActiveLine(s taskGraphSummary, t statusTier, g statusGlyphs, env statuslineEnv, spinning bool) string {
	running := renderRunningGlyphs(s, t, g)
	var focusFull, focusShort statusLine
	if s.focus != nil && t != tierNarrow {
		if id := sanitizeText(s.focus.Task, g.ascii); id != "" {
			focusShort = statusLine{{g.next + id, ansiDim}}
			if t == tierWide {
				focusFull = statusLine{{g.next + id + " (" + phaseLabel(s.focus.State) + ")", ansiDim}}
			}
		}
	}

	var costSeg statusLine
	if t == tierWide && s.costText != "" {
		costSeg = statusLine{{s.costText, ansiMagenta}}
	}

	sep := statusLine{{" ", ""}, {g.sep, ansiGrey}, {" ", ""}}
	if t == tierNarrow {
		sep = statusLine{{" ", ""}}
	}

	// Progressive width drop order:
	// cost -> focus phase -> focus -> bar -> truncation.
	candidates := make([]statusLine, 0, 5)
	if costSeg != nil {
		if focusFull != nil {
			candidates = append(candidates, joinStatusLine([]statusLine{
				renderHeadLine(s.percent, t, g, env.Frame, true, spinning), running, focusFull, costSeg,
			}, sep))
		} else {
			candidates = append(candidates, joinStatusLine([]statusLine{
				renderHeadLine(s.percent, t, g, env.Frame, true, spinning), running, costSeg,
			}, sep))
		}
	}
	if focusFull != nil {
		candidates = append(candidates, joinStatusLine([]statusLine{
			renderHeadLine(s.percent, t, g, env.Frame, true, spinning), running, focusFull,
		}, sep))
	}
	if focusShort != nil {
		candidates = append(candidates, joinStatusLine([]statusLine{
			renderHeadLine(s.percent, t, g, env.Frame, true, spinning), running, focusShort,
		}, sep))
	}
	candidates = append(candidates, joinStatusLine([]statusLine{
		renderHeadLine(s.percent, t, g, env.Frame, true, spinning), running,
	}, sep))
	if t != tierNarrow {
		candidates = append(candidates, joinStatusLine([]statusLine{
			renderHeadLine(s.percent, t, g, env.Frame, false, spinning), running,
		}, sep))
	}

	for _, c := range candidates {
		if c.fits(env.Width) {
			return c.paint(env.Color)
		}
	}
	return candidates[len(candidates)-1].fit(env.Width).paint(env.Color)
}

func renderHeadLine(percent int, t statusTier, g statusGlyphs, frame int, bar, spinning bool) statusLine {
	pc := percentCode(percent)
	pct := statusSeg{fmt.Sprintf("%d%%", percent), pc}
	lead := statusSeg{g.done, ansiBoldGreen}
	if spinning {
		lead = statusSeg{g.spin(frame), ansiCyan}
	}
	l := statusLine{lead}
	if t == tierNarrow {
		return append(l, statusSeg{" ", ""}, pct)
	}
	l = append(l, statusSeg{" spindle ", ""})
	if bar {
		cells := barCellsMedium
		if t == tierWide {
			cells = barCellsWide
		}
		n := min(max((percent*cells+50)/100, 0), cells)
		l = append(l,
			statusSeg{strings.Repeat(g.filled, n), pc},
			statusSeg{strings.Repeat(g.empty, cells-n), ansiGrey},
			statusSeg{" ", ""},
		)
	}
	return append(l, pct)
}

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

func renderRunningGlyphs(s taskGraphSummary, t statusTier, g statusGlyphs) statusLine {
	kinds := []struct {
		n           int
		glyph, code string
	}{
		{s.building + s.starting, g.agent, ansiGreen},
		{s.checking, g.job, ansiYellow},
		{s.reviewing, g.review, ansiBlue},
		{s.mergeReady + s.merging, g.done, ansiBoldGreen},
		{s.blocked + s.unreadable, g.needs, ansiRed},
	}

	counted := t == tierNarrow
	for _, k := range kinds {
		if k.n > maxRepeatGlyphs {
			counted = true
			break
		}
	}

	var l statusLine
	for _, k := range kinds {
		if k.n == 0 {
			continue
		}
		text := strings.Repeat(k.glyph, k.n)
		if t == tierNarrow || k.n > maxRepeatGlyphs {
			text = k.glyph + strconv.Itoa(k.n)
		}
		if counted && len(l) > 0 {
			l = append(l, statusSeg{" ", ""})
		}
		l = append(l, statusSeg{text, k.code})
	}
	if len(l) == 0 {
		return statusLine{{g.none, ansiGrey}}
	}
	return l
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
			if cut := cutRunes(reason, room); cut != "" {
				return head + ": " + cut + "..."
			}
		}
	}
	return capRunes(head, width)
}

func capRunes(s string, width int) string {
	return statusLine{{s, ""}}.fit(width).plain()
}

func cutRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	return termwidth.Cut(s, n)
}

func sanitizeText(s string, ascii bool) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsControl(r):
			b.WriteByte('?')
		case ascii && r >= 0x7f:
			b.WriteByte('?')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
