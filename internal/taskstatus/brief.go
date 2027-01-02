package taskstatus

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/rounds"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/termwidth"
)

const (
	defaultBriefWidth = 100
	maxBriefLines     = 7
)

// ClosedTask summarizes one closed task for `spindle brief`.
type ClosedTask struct {
	ID       string
	Outcome  task.Outcome // task.Done or task.Cancelled; empty is treated as task.Done
	ClosedAt time.Time    // exact close timestamp, or UTC midnight date when DayOnly is true
	DayOnly  bool         // true when ClosedAt only has YYYY-MM-DD precision from closing files
}

// BriefInput holds all inputs for the pure `spindle brief` digest renderer.
type BriefInput struct {
	Input
	Since      time.Time
	SinceLabel string // optional display label for Since (e.g. "1h", "2026-01-01T00:00:00Z")
	Closed     []ClosedTask
	Width      int
}

// Brief renders a compact, deterministic digest of wave progress, active/queued
// tasks, blockers/friction, recently closed tasks, and telemetry in at most 7
// non-empty lines. Every line fits within Width when Width > 0.
func Brief(in BriefInput) string {
	width := in.Width
	if width <= 0 {
		width = in.Input.Width
	}
	if width <= 0 {
		width = defaultBriefWidth
	}

	b := newBoard(in.Input)
	openSet := map[string]bool{}
	var (
		openCount    int
		runningItems []*item
		readyItems   []*item
		heldItems    []*item
		waitingItems []*item
		blockedItems []*item
		stubCount    int
		invalidItems []*item
	)

	for _, it := range b.in(running) {
		runningItems = append(runningItems, it)
		if it.inTree {
			openSet[it.id] = true
			openCount++
		}
	}
	for _, it := range b.in(ready) {
		readyItems = append(readyItems, it)
		if it.inTree {
			openSet[it.id] = true
			openCount++
		}
	}
	for _, it := range b.in(held) {
		heldItems = append(heldItems, it)
		if it.inTree {
			openSet[it.id] = true
			openCount++
		}
	}
	for _, it := range b.in(waiting) {
		waitingItems = append(waitingItems, it)
		if it.inTree {
			openSet[it.id] = true
			openCount++
		}
	}
	for _, it := range b.in(onPerson) {
		blockedItems = append(blockedItems, it)
		if it.inTree {
			openSet[it.id] = true
			openCount++
		}
	}
	for _, it := range b.in(stub) {
		if it.inTree {
			openSet[it.id] = true
			openCount++
			stubCount++
		}
	}
	for _, it := range b.in(invalid) {
		invalidItems = append(invalidItems, it)
		if it.inTree {
			openSet[it.id] = true
			openCount++
		}
	}

	closedList, doneCount := filterClosedTasks(in.Closed, in.Since, openSet)
	sinceWindow := briefSinceWindow(in.Since, in.SinceLabel)

	var lines []string
	addLine := func(line string) {
		line = strings.TrimSpace(clean(line))
		if line == "" || len(lines) >= maxBriefLines {
			return
		}
		lines = append(lines, cut(line, width))
	}

	// 1. Summary line.
	addLine(briefSummaryLine(openCount, doneCount, len(runningItems), len(readyItems), len(heldItems), len(waitingItems), len(blockedItems), stubCount, len(invalidItems), in.Since, sinceWindow))

	// 2. Done line.
	if len(closedList) > 0 {
		donePrefix := "done: "
		if !in.Since.IsZero() {
			donePrefix = "done since " + sinceWindow + ": "
		}
		var doneParts []string
		for _, c := range closedList {
			label := show(c.ID)
			if c.Outcome == task.Cancelled {
				label += " (cancelled)"
			}
			doneParts = append(doneParts, label)
		}
		addLine(joinBounded(donePrefix, doneParts, ", ", width))
	}

	// 3. Running line.
	if len(runningItems) > 0 {
		var parts []string
		for _, it := range runningItems {
			state := "in_progress"
			if it.record != nil && it.record.State != "" {
				state = string(it.record.State)
			}
			parts = append(parts, fmt.Sprintf("%s (%s)", show(it.id), state))
		}
		addLine(joinBounded("running: ", parts, ", ", width))
	}

	// 4. Next line (ready, held, waiting).
	nextItems := make([]*item, 0, len(readyItems)+len(heldItems)+len(waitingItems))
	nextItems = append(nextItems, readyItems...)
	nextItems = append(nextItems, heldItems...)
	nextItems = append(nextItems, waitingItems...)
	if len(nextItems) > 0 {
		parts := make([]string, 0, len(nextItems))
		for _, it := range nextItems {
			parts = append(parts, show(it.id))
		}
		addLine(joinBounded("next: ", parts, ", ", width))
	}

	// 5. Blockers line.
	if blockerParts := briefBlockers(b, blockedItems, invalidItems); len(blockerParts) > 0 {
		addLine(joinBounded("blockers: ", blockerParts, "; ", width))
	}

	// 6. Friction line.
	if frictionParts := briefFriction(b); len(frictionParts) > 0 {
		addLine(joinBounded("friction: ", frictionParts, "; ", width))
	}

	// 7. Telemetry line.
	if tele := briefTelemetry(in.Telemetry, in.BlendedTelemetry); tele != "" {
		addLine(tele)
	}

	if len(lines) > maxBriefLines {
		lines = lines[:maxBriefLines]
	}
	return strings.Join(lines, "\n") + "\n"
}

func briefSinceWindow(since time.Time, label string) string {
	if s := clean(label); s != "" {
		return s
	}
	if since.IsZero() {
		return ""
	}
	return since.UTC().Format(time.RFC3339)
}

func briefSummaryLine(openCount, doneCount, runningCount, readyCount, heldCount, waitingCount, blockedCount, stubCount, invalidCount int, since time.Time, sinceWindow string) string {
	if openCount == 0 && doneCount == 0 {
		return "spindle: idle (0 open tasks)"
	}
	if openCount == 0 {
		if !since.IsZero() {
			return fmt.Sprintf("spindle: %d done since %s", doneCount, sinceWindow)
		}
		return fmt.Sprintf("spindle: 100%% (%d/%d tasks; 0 open)", doneCount, doneCount)
	}

	total := doneCount + openCount
	pct := 0
	if total > 0 {
		pct = (doneCount * 100) / total
	}
	var counts []string
	if runningCount > 0 {
		counts = append(counts, fmt.Sprintf("%d running", runningCount))
	}
	if readyCount > 0 {
		counts = append(counts, fmt.Sprintf("%d ready", readyCount))
	}
	if heldCount > 0 {
		counts = append(counts, fmt.Sprintf("%d held", heldCount))
	}
	if waitingCount > 0 {
		counts = append(counts, fmt.Sprintf("%d waiting", waitingCount))
	}
	if blockedCount > 0 {
		counts = append(counts, fmt.Sprintf("%d blocked", blockedCount))
	}
	if stubCount > 0 {
		counts = append(counts, fmt.Sprintf("%d stub", stubCount))
	}
	if invalidCount > 0 {
		counts = append(counts, fmt.Sprintf("%d invalid", invalidCount))
	}
	return fmt.Sprintf("spindle: %d%% (%d/%d tasks; %s)", pct, doneCount, total, strings.Join(counts, ", "))
}

func filterClosedTasks(closed []ClosedTask, since time.Time, openSet map[string]bool) ([]ClosedTask, int) {
	if len(closed) == 0 {
		return nil, 0
	}
	byID := map[string]ClosedTask{}
	for _, c := range closed {
		if c.ID == "" || openSet[c.ID] {
			continue
		}
		if c.Outcome != "" && c.Outcome != task.Done && c.Outcome != task.Cancelled {
			continue
		}
		if !closedMatchesSince(c, since) {
			continue
		}
		prev, exists := byID[c.ID]
		if !exists || c.ClosedAt.After(prev.ClosedAt) {
			byID[c.ID] = c
		}
	}
	out := make([]ClosedTask, 0, len(byID))
	doneCount := 0
	for _, c := range byID {
		out = append(out, c)
		if c.Outcome == "" || c.Outcome == task.Done {
			doneCount++
		}
	}
	slices.SortFunc(out, func(a, b ClosedTask) int {
		if !a.ClosedAt.Equal(b.ClosedAt) {
			if a.ClosedAt.After(b.ClosedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out, doneCount
}

func closedMatchesSince(c ClosedTask, since time.Time) bool {
	if since.IsZero() {
		return true
	}
	if c.ClosedAt.IsZero() {
		return false
	}
	if c.DayOnly {
		// Day-level dates (YYYY-MM-DD) cover the full UTC calendar day.
		endOfDay := time.Date(c.ClosedAt.Year(), c.ClosedAt.Month(), c.ClosedAt.Day(), 23, 59, 59, int(time.Second-time.Nanosecond), time.UTC)
		return !endOfDay.Before(since.UTC())
	}
	return !c.ClosedAt.Before(since)
}

func briefBlockers(b *board, blockedItems, invalidItems []*item) []string {
	var parts []string
	for _, f := range b.Faults {
		if msg := clean(f); msg != "" {
			parts = append(parts, "fault: "+msg)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b.Harnesses)) {
		h := b.Harnesses[name]
		if msg := clean(h.Refusal.Reason); msg != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", name, msg))
		} else if h.Stopped() {
			parts = append(parts, fmt.Sprintf("%s: stopped (%d failures)", name, len(h.Failures)))
		}
	}
	for _, it := range blockedItems {
		reason := briefBlockerReason(b, it)
		parts = append(parts, fmt.Sprintf("%s: %s", show(it.id), reason))
	}
	for _, it := range invalidItems {
		reason := "invalid task"
		if probs := b.Graph.Problems(it.id); len(probs) > 0 {
			if msg := clean(probs[0].Error()); msg != "" {
				reason = msg
			}
		}
		parts = append(parts, fmt.Sprintf("%s: %s", show(it.id), reason))
	}
	return parts
}

func briefBlockerReason(b *board, it *item) string {
	switch {
	case it.unreadable != nil:
		if msg := clean(cause(it.unreadable)); msg != "" {
			return "unreadable (" + msg + ")"
		}
		return "unreadable record"
	case it.refused != "":
		return clean(it.refused)
	case it.record != nil && b.waitsForApproval(it):
		var pending []string
		for _, cond := range b.Conditions[it.id] {
			if cond.Status == "pending" {
				pending = append(pending, cond.Name)
			}
		}
		if len(pending) > 0 {
			return "waiting for approval (" + strings.Join(pending, ", ") + ")"
		}
		if dec := b.Decisions[it.id]; clean(dec.Reason) != "" {
			return "waiting for approval (" + clean(dec.Reason) + ")"
		}
		return "waiting for approval"
	case it.record != nil && clean(it.record.Reason) != "":
		return clean(it.record.Reason)
	case clean(it.wait.Text) != "":
		return clean(it.wait.Text)
	default:
		return "blocked"
	}
}

type frictionEntry struct {
	id           string
	failedRounds int
	swing        bool
	attempt      int
	text         string
}

func briefFriction(b *board) []string {
	var entries []frictionEntry
	for _, it := range b.items {
		if !it.inTree || it.record == nil {
			continue
		}
		rec := it.record
		failedRounds, ruleNames := summarizeFailedRounds(rec.Rounds)
		swingRules := rounds.Swing(rec.Rounds)
		hasSwing := len(swingRules) > 0
		retries := retryCount(rec)
		if failedRounds == 0 && !hasSwing && retries <= 1 {
			continue
		}

		var detail string
		switch {
		case hasSwing:
			var clashNames []string
			for _, f := range swingRules {
				if f.Clashes {
					clashNames = append(clashNames, ruleLabel(f.Rule))
				}
			}
			if len(clashNames) == 0 {
				clashNames = ruleNames
			}
			detail = fmt.Sprintf("%s, swing: %s", counted(failedRounds, "round", "rounds"), strings.Join(clashNames, "/"))
		case failedRounds > 0:
			detail = counted(failedRounds, "round", "rounds")
			if len(ruleNames) > 0 {
				detail += ", " + strings.Join(ruleNames, ", ")
			}
		case rec.Attempt > 1:
			detail = fmt.Sprintf("attempt %d", rec.Attempt)
		default:
			detail = fmt.Sprintf("%d retries", retries)
		}

		entries = append(entries, frictionEntry{
			id:           it.id,
			failedRounds: failedRounds,
			swing:        hasSwing,
			attempt:      max(rec.Attempt, retries),
			text:         fmt.Sprintf("%s (%s)", show(it.id), detail),
		})
	}
	slices.SortFunc(entries, func(a, b frictionEntry) int {
		if a.swing != b.swing {
			if a.swing {
				return -1
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(b.failedRounds, a.failedRounds),
			cmp.Compare(b.attempt, a.attempt),
			cmp.Compare(a.id, b.id),
		)
	})
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.text)
	}
	return out
}

func summarizeFailedRounds(rs []rounds.Round) (failedCount int, ruleNames []string) {
	seen := map[string]bool{}
	for _, r := range rs {
		roundFailed := false
		for _, res := range r {
			if res.Verdict != rounds.Failed {
				continue
			}
			roundFailed = true
			name := ruleLabel(res.Rule)
			if !seen[name] {
				seen[name] = true
				ruleNames = append(ruleNames, name)
			}
		}
		if roundFailed {
			failedCount++
		}
	}
	return failedCount, ruleNames
}

func ruleLabel(r rounds.Rule) string {
	if s := clean(r.Name); s != "" {
		return s
	}
	if r.Kind != "" {
		return string(r.Kind)
	}
	return "rule"
}

func retryCount(rec *lifecycle.Record) int {
	n := rec.Attempt
	if c := rec.Counts.Launches + rec.Counts.Losses + rec.Counts.GateErrors + rec.Counts.ReviewerLosses + rec.Counts.Nudges; c > n {
		n = c
	}
	return n
}

func briefTelemetry(s *telemetry.Summary, bs *telemetry.BlendedSummary) string {
	if s == nil && bs != nil && bs.Summary.TotalRecords > 0 {
		sum := bs.Summary
		s = &sum
	}
	if s == nil || (s.TotalRecords == 0 && s.Overall.Samples == 0) {
		if bs != nil && bs.Overall.HasPrior {
			return fmt.Sprintf("telemetry: cold-start priors r1=%.0f%% diff=%.0fl",
				bs.Overall.BlendedReviewR1*100, bs.Overall.BlendedDiffLines)
		}
		return ""
	}
	parts := []string{
		"r1=" + fmtBriefPct(s.Overall.ReviewFirstPassRate),
		"x-vendor=" + fmtBriefPct(s.Overall.CrossVendorR1Rate),
		fmt.Sprintf("swings=%d", s.Overall.TotalSwings),
	}
	if s.Overall.EscapeRate != nil {
		parts = append(parts, "escape="+fmtBriefPct(s.Overall.EscapeRate))
	}
	slicesCount := s.TotalRecords
	if slicesCount == 0 {
		slicesCount = s.Overall.Samples
	}
	parts = append(parts, fmt.Sprintf("slices=%d", slicesCount))
	if bs != nil && bs.Overall.HasPrior {
		parts = append(parts, fmt.Sprintf("blended-r1=%.0f%%", bs.Overall.BlendedReviewR1*100))
	}
	return "telemetry: " + strings.Join(parts, " ")
}

func fmtBriefPct(p *float64) string {
	if p == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", *p*100)
}

// joinBounded renders prefix + items separated by sep within width cells.
// When not all items fit, it truncates cleanly and appends "+N more".
func joinBounded(prefix string, items []string, sep string, width int) string {
	if len(items) == 0 {
		return ""
	}
	cleaned := make([]string, len(items))
	for i, it := range items {
		cleaned[i] = clean(it)
	}
	full := prefix + strings.Join(cleaned, sep)
	if width <= 0 || termwidth.Width(full) <= width {
		return full
	}

	// Greedily add as many items as fit while leaving room for "+N more".
	cur := prefix
	included := 0
	for i, it := range cleaned {
		rem := len(cleaned) - (i + 1)
		var cand string
		if included == 0 {
			cand = cur + it
		} else {
			cand = cur + sep + it
		}
		if rem > 0 {
			suffix := fmt.Sprintf("%s+%d more", sep, rem)
			if termwidth.Width(cand+suffix) > width {
				break
			}
		} else if termwidth.Width(cand) > width {
			break
		}
		cur = cand
		included++
	}

	if included == 0 {
		if len(cleaned) == 1 {
			return cut(prefix+cleaned[0], width)
		}
		suffix := fmt.Sprintf("%s+%d more", sep, len(cleaned)-1)
		room := width - termwidth.Width(prefix) - termwidth.Width(suffix)
		if room >= 4 {
			return prefix + cut(cleaned[0], room) + suffix
		}
		return cut(fmt.Sprintf("%s+%d more", prefix, len(cleaned)), width)
	}

	rem := len(cleaned) - included
	if rem > 0 {
		return cut(fmt.Sprintf("%s%s+%d more", cur, sep, rem), width)
	}
	return cut(cur, width)
}
