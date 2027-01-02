package taskstatus

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/termwidth"
)

// The most entries of each list. The text says how many are left out.
const (
	mostPerson  = 6
	mostRunning = 8
	mostOthers  = 5
	mostInvalid = 3
)

// Overview is the text of `spindle status`: what waits for the user first,
// then what runs, then what comes next.
func Overview(in Input) string {
	b, p := newBoard(in), newPage(in.Width)
	b.summary(p)
	b.onPerson(p)
	b.lists(p)
	b.invalid(p)
	b.rest(p)
	b.telemetry(p)
	return p.String()
}

func (b *board) summary(p *page) {
	total := 0
	var parts, apart []string
	for _, c := range []struct {
		place place
		words string
	}{
		{onPerson, "waiting on you"}, {running, "in progress"}, {ready, "ready"}, {held, "held back"},
		{waiting, "waiting for others"}, {stub, "without a spec"}, {invalid, "invalid"},
	} {
		n := 0
		for _, it := range b.in(c.place) {
			if it.inTree {
				n++
			}
		}
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, c.words))
		}
		total += n
	}
	if n := b.problems(); n > 0 {
		apart = append(apart, counted(n, "problem holds back starts", "problems hold back starts"))
	}
	if n := len(slices.DeleteFunc(b.in(onPerson), func(it *item) bool { return it.inTree })); n > 0 {
		apart = append(apart, counted(n, "closed task waits for you", "closed tasks wait for you"))
	}
	head := fmt.Sprintf("%d open: %s", total, strings.Join(parts, ", "))
	switch {
	case total == 0 && len(apart) == 0:
		head = "no open tasks"
	case total == 0:
		head = "0 open"
	}
	p.text(0, strings.Join(append([]string{head}, apart...), "; "))
	if !b.Serving {
		p.text(0, "spindle serve is not running, so nothing starts or moves on. Start it:")
		p.exact(2, "spindle serve")
	}
}

// problems counts what holds back the starts of more than one task.
func (b *board) problems() int {
	n := len(b.Faults)
	for _, h := range b.Harnesses {
		if h.Stopped() {
			n++
		}
		if h.Refusal.Reason != "" {
			n++
		}
	}
	return n
}

// onPerson lists what only the user can move on. What holds back every task
// comes first, because it unblocks the most.
func (b *board) onPerson(p *page) {
	single := slices.DeleteFunc(b.in(onPerson), b.failedOnStopped)
	if b.problems() == 0 && len(single) == 0 {
		return
	}
	p.section("waiting on you:")
	for _, f := range b.Faults {
		p.text(2, "no new task starts")
		p.quote(4, f, 0)
	}
	b.harnesses(p)
	for _, it := range single[:min(len(single), mostPerson)] {
		b.personEntry(p, it)
	}
	all(p, 2, ids(single), mostPerson)
}

// harnesses names each harness that starts no sessions, with the tasks that
// failed on it.
func (b *board) harnesses(p *page) {
	for _, name := range slices.Sorted(maps.Keys(b.Harnesses)) {
		h := b.Harnesses[name]
		if h.Refusal.Reason != "" {
			p.text(2, name+" cannot start sessions; spindle tries again by itself once this is fixed")
			p.quote(4, h.Refusal.Reason, 0)
		}
		if !h.Stopped() {
			continue
		}
		since := ""
		if a, ok := age(b.Now, h.StoppedAt); ok {
			since = " (" + a + " ago)"
		}
		p.text(2, fmt.Sprintf("%s is stopped%s: %s failed on it in a row, so it starts no sessions", name, since, tasks(len(h.Failures))))
		p.text(4, "Fix the cause, then let a task try again. The first one that works ends the stop.")
		failures := slices.SortedFunc(slices.Values(h.Failures), func(x, y lifecycle.Failure) int {
			return cmp.Or(cmp.Compare(b.unblocks(y.Task), b.unblocks(x.Task)), cmp.Compare(x.Task, y.Task))
		})
		var failed []string
		for i, f := range failures {
			failed = append(failed, f.Task)
			if i < mostOthers {
				b.failure(p, f)
			}
		}
		all(p, 4, failed, mostOthers)
	}
}

func (b *board) unblocks(id string) int {
	if it, ok := b.byID[id]; ok {
		return it.entry.Unblocks
	}
	return 0
}

// failure writes one task that failed on a stopped harness.
func (b *board) failure(p *page, f lifecycle.Failure) {
	p.head(4, f.Task, "", unblocking(b.unblocks(f.Task))+":")
	b.whole(p, 6, f.Task, p.quote(6, f.Reason, 2))
	it, ok := b.byID[f.Task]
	switch {
	case !ok || it.place == gone || it.place == over:
		p.text(6, "is no longer open on the main branch")
	case b.failedOnStopped(it):
		b.command(p, 6, it, lifecycle.Request{Command: lifecycle.CommandReply})
	case it.place == onPerson:
		p.text(6, "waits for you for another reason, see below")
	case f.Try:
		p.text(6, "is trying again")
	}
}

// whole names the command that shows what was cut.
func (b *board) whole(p *page, indent int, id string, short bool) {
	if name, ok := shell(id); short && ok {
		p.about(indent, id, "the whole text: spindle status "+name)
	}
}

// failedOnStopped reports whether the entry of a stopped harness already names
// the task with this reason.
func (b *board) failedOnStopped(it *item) bool {
	if it.place != onPerson || it.record == nil || it.record.State != lifecycle.Blocked {
		return false
	}
	h := b.Harnesses[it.record.Harness]
	return h.Stopped() && slices.ContainsFunc(h.Failures, func(f lifecycle.Failure) bool {
		return f.Task == it.id && f.Reason == it.record.Reason
	})
}

func unblocking(n int) string {
	if n == 0 {
		return ""
	}
	return " (unblocks " + tasks(n) + ")"
}

func priorityBadge(it *item) string {
	var parts []string
	switch it.entry.Priority {
	case task.PriorityUrgent:
		parts = append(parts, "[urgent]")
	case task.PriorityHigh:
		parts = append(parts, "[high]")
	case task.PriorityNormal:
	}
	if it.entry.Aged && (it.place == ready || it.place == held) {
		parts = append(parts, "(aged)")
	}
	return strings.Join(parts, " ")
}

func (b *board) personEntry(p *page, it *item) {
	tail := unblocking(it.entry.Unblocks)
	if badge := priorityBadge(it); badge != "" {
		tail = " " + badge + tail
	}
	p.head(2, it.id, it.title, tail)

	r := it.record
	switch {
	case it.unreadable != nil:
		p.text(4, unreadableWords(it)+":")
		b.whole(p, 4, it.id, p.quote(4, cause(it.unreadable), 2))
		p.text(4, "finish it with the spindle that wrote it, or start over:")
		b.command(p, 4, it, lifecycle.Request{Command: lifecycle.CommandReply, Text: "<text>", Fresh: true})
	case it.refused != "":
		p.text(4, "cannot start until this is fixed:")
		p.quote(4, it.refused, 0) // with the way out
	case r.State.Final():
		b.whole(p, 4, it.id, p.quote(4, it.wait.Text, 2))
		how := "to drop the correction:"
		if r.Kept != "" {
			how = "to clean up again:"
		}
		if q := (lifecycle.Request{Command: lifecycle.CommandCancel}); b.takes(it, q) {
			p.text(4, how)
			b.command(p, 4, it, q)
		}
	case r.State == lifecycle.MergeReady:
		if b.waitsForApproval(it) {
			dec := b.Decisions[it.id]
			p.text(4, "is finished and waits for your approval:")
			if dec.Waits {
				if formatted := formatDecision(dec); formatted != "" {
					p.quote(4, formatted, 0)
				}
			}
			for _, cond := range b.Conditions[it.id] {
				if cond.Status == "pending" {
					label := cond.Name
					if cond.Part {
						label += " (part)"
					}
					p.quote(4, fmt.Sprintf("%s: %s", label, cond.Rule), 0)
					if name, ok := shell(it.id + "/" + cond.Name); ok && b.By != lifecycle.Builder {
						p.about(4, it.id, "spindle task approve "+name)
					}
				}
			}
			if r.Candidate != nil && len(r.Candidate.GateDualNotes) > 0 {
				p.quote(4, "changed gates: "+strings.Join(r.Candidate.GateDualNotes, "; "), 0)
			}
			if r.Review != nil && r.Review.SameVendorNote {
				p.text(4, "note: reviewed by a same-vendor fresh session (only one vendor configured)")
			}
			if dec.Waits && (r.Candidate == nil || r.Candidate.ReviewKey == "" || r.Approval.ReviewKey != r.Candidate.ReviewKey) {
				b.command(p, 4, it, lifecycle.Request{Command: lifecycle.CommandApprove})
			}
			if r.Candidate != nil && r.Candidate.Ref != "" {
				p.address(4, r.Candidate.Ref)
			}
			return
		}
		p.text(4, "is finished; merge its pull request:")
		if r.Review != nil && r.Review.SameVendorNote {
			p.text(4, "note: reviewed by a same-vendor fresh session (only one vendor configured)")
		}
		if r.Candidate != nil && r.Candidate.Ref != "" {
			p.address(4, r.Candidate.Ref)
		}
	case r.State != lifecycle.Blocked:
		p.text(4, "cannot start; spindle tries again by itself once this is fixed:")
		p.quote(4, it.wait.Text, 0) // with the way out
	default:
		b.whole(p, 4, it.id, p.quote(4, r.Reason, 2))
		q := lifecycle.Request{Command: lifecycle.CommandReply}
		needsInput := r.BlockedBy == lifecycle.EventNeedsInput
		if open := b.Open[it.id]; needsInput && open != "" {
			p.exact(4, open)
			return
		}
		if needsInput || r.BlockedBy == lifecycle.EventBlock {
			q.Text = "<text>" // without an answer the session asks again
		}
		b.command(p, 4, it, q)
	}
}

func unreadableWords(it *item) string {
	if !it.inTree {
		return "is no longer open on the main branch, and its record cannot be read"
	}
	return "its record cannot be read"
}

// takes reports whether the one who asks may give the command now. What a
// record that cannot be read allows is known only to the store: a user may
// start over.
func (b *board) takes(it *item, q lifecycle.Request) bool {
	if it.unreadable != nil {
		return b.By != lifecycle.Builder
	}
	q.By = b.By
	return lifecycle.Check(*it.record, q, lifecycle.Situation{NeededBy: b.neededBy(it.id)}) == nil
}

// command writes a command about the task, unless it would be refused.
func (b *board) command(p *page, indent int, it *item, q lifecycle.Request) {
	name, ok := shell(it.id)
	if !ok || !b.takes(it, q) {
		return
	}
	out := "spindle " + string(q.Command) + " " + name
	if q.Text != "" {
		out += ` "` + q.Text + `"`
	}
	if q.Fresh {
		out += " --fresh"
	}
	p.about(indent, it.id, out)
}

func cause(u *lifecycle.UnreadableError) string {
	if u.Err == nil {
		return "unknown reason"
	}
	return u.Err.Error()
}

// lists writes the tasks that need nothing from the user now.
func (b *board) lists(p *page) {
	b.list(p, "in progress:", b.in(running), mostRunning, func(it *item) string {
		text := b.doing(it)
		if it.title != "" {
			text += " · " + it.title
		}
		if badge := priorityBadge(it); badge != "" {
			return badge + " " + text
		}
		return text
	})
	title := func(it *item) string { return it.title }
	readyText := func(it *item) string {
		if badge := priorityBadge(it); badge != "" {
			if it.title == "" {
				return badge
			}
			return badge + " " + it.title
		}
		return it.title
	}
	heading := "ready, each starts when a slot is free:"
	if why := b.holdsStarts(); why != "" {
		heading = "ready, but " + why + ":"
	}
	b.list(p, heading, b.in(ready), mostOthers, readyText)
	b.list(p, "held back:", b.in(held), mostOthers, func(it *item) string {
		if badge := priorityBadge(it); badge != "" {
			return badge + " " + b.heldBy(it)
		}
		return b.heldBy(it)
	})
	b.list(p, "waiting for other tasks:", b.in(waiting), mostOthers, func(it *item) string {
		text := "needs " + names(b.openNeeds(it.id))
		if badge := priorityBadge(it); badge != "" {
			return badge + " " + text
		}
		return text
	})
	next, _ := b.stubs()
	b.list(p, "without a spec, could start next if they had one:", next, mostOthers, title)
	b.list(p, "no longer open on the main branch, spindle serve cleans up:", b.in(gone), mostOthers, title)
}

func (b *board) list(p *page, title string, items []*item, most int, text func(*item) string) {
	if len(items) == 0 {
		return
	}
	p.section(title)
	var rows [][2]string
	for _, it := range items[:min(len(items), most)] {
		rows = append(rows, [2]string{p.id(2, it.id), text(it)})
	}
	p.rows(2, rows)
	more(p, ids(items), most)
}

// all names every id after the first ones, over as many lines as it takes.
func all(p *page, indent int, ids []string, after int) {
	if len(ids) > after {
		p.items(indent, fmt.Sprintf("and %d more:", len(ids)-after), ids[after:])
	}
}

// more counts what a list leaves out, and names what fits in the line.
func more(p *page, all []string, most int) {
	if len(all) <= most {
		return
	}
	out := fmt.Sprintf("and %d more: %s", len(all)-most, show(all[most]))
	for _, id := range all[most+1:] {
		next := out + ", " + show(id)
		if termwidth.Width(next) > p.width-2-len(", ...") {
			out += ", ..."
			break
		}
		out = next
	}
	p.line(2, out)
}

func ids(items []*item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.id)
	}
	return out
}

// stubs parts the tasks without a spec into those that need no open task and
// the others.
func (b *board) stubs() (next, later []*item) {
	for _, it := range b.in(stub) {
		if len(b.openNeeds(it.id)) == 0 {
			next = append(next, it)
		} else {
			later = append(later, it)
		}
	}
	return next, later
}

// doing says in a few words how far a started task is, and what it waits for.
func (b *board) doing(it *item) string {
	r := it.record
	if r == nil {
		return "running, but it has no record"
	}
	switch it.wait.For {
	case lifecycle.ForPerson:
		if b.AutoLand && r.State == lifecycle.MergeReady && !b.waitsForApproval(it) {
			if r.Lane {
				return "finished, holds a landing lane"
			}
			return "finished, waiting for a landing lane"
		}
		if b.refusedByHarness(it) {
			return "waits, because " + r.Harness + " cannot start sessions"
		}
		return "waits for you"
	case lifecycle.ForSlot:
		if !b.Serving {
			return "waits for spindle serve"
		}
		return "waits for a free slot"
	case lifecycle.ForTrunk:
		return "waits for the main branch"
	case lifecycle.ForHarness:
		return "waits, because " + r.Harness + " is stopped"
	case lifecycle.ForSession:
		if r.State == lifecycle.Starting {
			return b.lasting("starting", r)
		}
		if r.State == lifecycle.Reviewing {
			return "reviewing"
		}
		out := b.lasting("working", r)
		if a, ok := age(b.Now, r.Lease.Renewed); ok {
			out += ", last progress " + a + " ago"
		}
		return out
	case lifecycle.ForSpindle:
		return b.underWay(it)
	case lifecycle.ForNobody:
		return "waits for nothing"
	}
	return string(r.State)
}

// lasting adds the age of the session.
func (b *board) lasting(word string, r *lifecycle.Record) string {
	if a, ok := age(b.Now, r.LaunchedAt); ok {
		return word + " for " + a
	}
	if r.LaunchedAt.IsZero() {
		return word
	}
	return word + ", age unknown because the clock went back"
}

// underWay says what spindle itself does for the task now.
func (b *board) underWay(it *item) string {
	r := it.record
	out := ""
	switch {
	case r.State.Final():
		return "closed, the cleanup is under way"
	case r.State == lifecycle.Checking:
		return "checking gates and milestones"
	case r.State == lifecycle.Reviewing:
		return "starting end review"
	case r.State == lifecycle.Merging:
		if r.LandingPart != "" {
			return "landing part " + r.LandingPart + " onto the main branch"
		}
		return "landing onto the main branch"
	case r.State == lifecycle.MergeReady:
		if r.Lane {
			out = "finished, holds a landing lane"
		} else if b.AutoLand && !b.waitsForApproval(it) {
			out = "finished, waiting for a landing lane"
		} else {
			out = "finished, its pull request comes next"
			if _, ok := r.Effect(lifecycle.Withdraw); ok {
				out = "finished, its old pull request is being closed"
			}
		}
	case r.Launched:
		return b.lasting("starting", r)
	default:
		return "starting"
	}
	if d := it.wait.Until.Sub(b.Now); !it.wait.Until.IsZero() && d > 0 {
		out += "; the last try failed"
	}
	return out
}

// heldBy says which task a held one lets go first.
func (b *board) heldBy(it *item) string {
	who := names(it.entry.Holders)
	if first, ok := b.byID[it.entry.Holders[0]]; ok && first.place == held {
		return "may change the same files as " + who + ", which goes first"
	}
	return "may change the same files as " + who
}

// invalid lists the files that someone must repair. Tasks that are invalid
// only because of these are counted.
func (b *board) invalid(p *page) {
	var broken []*item
	spread := 0
	for _, it := range b.items {
		problems := b.Graph.Problems(it.id)
		switch {
		case len(problems) == 0:
		case b.spread(it.id, problems):
			spread++
		default:
			broken = append(broken, it)
		}
	}
	if len(broken) == 0 {
		return
	}
	p.section("invalid files:")
	for _, it := range broken[:min(len(broken), mostInvalid)] {
		problems := b.Graph.Problems(it.id)
		name, ok := shell(it.id)
		if n := len(problems); n > 1 {
			first := fmt.Sprintf("the first of %d problems", n)
			if !ok || !p.about(2, it.id, first+"; see all: spindle status "+name) {
				p.text(2, first+":")
			}
		}
		short := p.quote(2, problems[0].Error(), 3) // it names the folder, and so the task
		b.whole(p, 2, it.id, short && len(problems) == 1)
	}
	more(p, ids(broken), mostInvalid)
	if spread > 0 {
		p.text(2, tasks(spread)+" cannot start because of these")
	}
}

// spread reports whether the only problem of a task is an invalid task that
// it needs.
func (b *board) spread(id string, problems []task.Problem) bool {
	return len(problems) == 1 && problems[0].Key == "needs" &&
		slices.ContainsFunc(b.openNeeds(id), func(need string) bool {
			return problems[0].Rule == fmt.Sprintf("%q is invalid", need)
		})
}

// rest counts what has no list, and names the old records.
func (b *board) rest(p *page) {
	var lines []string
	if _, later := b.stubs(); len(later) > 0 {
		lines = append(lines, tasks(len(later))+" without a spec, after other tasks")
	}
	if n := len(b.in(over)); n > 0 {
		lines = append(lines, tasks(n)+" closed, the cleanup is under way")
	}
	if len(lines) > 0 {
		p.section("also: " + strings.Join(lines, "; "))
	}
	if len(b.PolicyWarnings) > 0 || len(b.PluginWarnings) > 0 {
		p.section("warnings:")
		if len(b.PolicyWarnings) > 0 {
			p.text(2, "merge policy types without paths (reviewer only; add paths = [] to silence): "+strings.Join(b.PolicyWarnings, ", "))
		}
		for _, w := range b.PluginWarnings {
			p.text(2, w)
		}
	}
	if len(b.SetAside) == 0 {
		return
	}
	p.section("old records that could not be read; delete them when you need nothing from them:")
	for _, c := range b.SetAside[:min(len(b.SetAside), mostOthers)] {
		p.exact(2, c.Path)
	}
	if n := len(b.SetAside) - mostOthers; n > 0 {
		p.text(2, fmt.Sprintf("and %d more in the same folder", n))
	}
}

func (b *board) telemetry(p *page) {
	var text string
	switch {
	case b.BlendedTelemetry != nil && (b.BlendedTelemetry.Summary.TotalRecords > 0 || b.BlendedTelemetry.Overall.HasPrior):
		text = telemetry.FormatBlendedSummary(*b.BlendedTelemetry, p.width)
	case b.Telemetry != nil && b.Telemetry.TotalRecords > 0:
		text = telemetry.FormatSummary(*b.Telemetry, p.width)
	default:
		return
	}
	p.gap()
	for line := range strings.Lines(text) {
		p.exact(0, strings.TrimRight(line, "\n"))
	}
}

func formatDecision(d mergepolicy.Decision) string {
	var parts []string
	if d.Reason != "" {
		parts = append(parts, d.Reason)
	}
	for _, m := range d.Types {
		if len(m.Files) > 0 {
			parts = append(parts, fmt.Sprintf("%s: %s", m.Type, strings.Join(m.Files, ", ")))
		} else if m.Answer != "" && !strings.Contains(d.Reason, m.Type) {
			parts = append(parts, fmt.Sprintf("%s (reviewer: %s)", m.Type, m.Answer))
		}
	}
	return strings.Join(parts, "; ")
}
