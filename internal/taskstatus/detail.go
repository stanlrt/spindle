package taskstatus

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/task"
)

// Event is one thing that happened to a task.
type Event struct {
	At time.Time
	// Event may be empty. Text then stands alone.
	Event lifecycle.Event
	Text  string
}

// mostEvents is the number of events that the text of one task shows.
const mostEvents = 8

// Detail is the text of `spindle status <id>`. events are those of the task,
// oldest first. It is false when no open task and no record has the id.
func Detail(in Input, id string, events []Event) (string, bool) {
	b := newBoard(in)
	it, ok := b.byID[id]
	if !ok {
		return "", false
	}
	p := newPage(in.Width)
	p.head(0, it.id, it.title, "")
	if !b.Serving {
		p.text(0, "spindle serve is not running, so nothing starts or moves on. Start it:")
		p.exact(2, "spindle serve")
	}
	p.gap()
	b.state(p, it)
	b.neighbours(p, it)
	b.work(p, it)
	b.events(p, events)
	commands := slices.DeleteFunc(b.commands(it), func(c string) bool {
		return !p.fitsAbout(2, it.id, c)
	})
	if len(commands) > 0 {
		p.section("commands:")
	}
	for _, c := range commands {
		p.exact(2, c)
	}
	return p.String(), true
}

// state writes the state and the whole reason.
func (b *board) state(p *page, it *item) {
	state, reason := b.stateOf(it)
	p.field("state", state)
	if it.entry.Priority != task.PriorityNormal || (it.entry.Aged && (it.place == ready || it.place == held)) {
		prioText := string(it.entry.Priority)
		if prioText == "" {
			prioText = "normal"
		}
		if it.entry.Aged && (it.place == ready || it.place == held) {
			prioText += " (aged)"
		}
		p.field("priority", prioText)
	}
	if reason != "" {
		p.fieldQuote("reason", reason)
	}
	if it.closed != nil {
		p.field("note", "was closed before and is open again; spindle serve drops the old record first")
	}
	for i, problem := range b.Graph.Problems(it.id) {
		label := ""
		if i == 0 {
			label = "problems"
		}
		p.fieldQuote(label, problem.Error())
	}
}

func (b *board) stateOf(it *item) (state, reason string) {
	switch it.place {
	case onPerson:
		if it.unreadable != nil {
			return "waits for you; " + unreadableWords(it), cause(it.unreadable)
		}
		if it.refused != "" {
			return "cannot start, waits for you", it.refused
		}
		switch r := it.record; {
		case r.State == lifecycle.MergeReady:
			if b.waitsForApproval(it) {
				reason := ""
				if dec := b.Decisions[it.id]; dec.Waits {
					reason = formatDecision(dec)
				}
				if pending := b.pendingConditionNames(it.id); len(pending) > 0 {
					msg := "pending human condition(s): " + strings.Join(pending, ", ")
					if reason != "" {
						reason += "; " + msg
					} else {
						reason = msg
					}
				}
				return "finished, waits for your approval", reason
			}
			return "finished, waits for you to merge its pull request", ""
		case r.State.Final():
			return "closed, but something is left for you", it.wait.Text
		case r.State == lifecycle.Starting:
			return "cannot start, waits for you", it.wait.Text
		}
		return "waits for you", it.wait.Text
	case running:
		if it.record != nil && (it.wait.For == lifecycle.ForHarness || it.wait.For == lifecycle.ForTrunk || b.refusedByHarness(it)) {
			return b.doing(it), it.wait.Text
		}
		return b.doing(it), ""
	case ready:
		if why := b.holdsStarts(); why != "" {
			return "ready, but " + why, ""
		}
		return "ready, starts when a slot is free", ""
	case held:
		return "held back", it.entry.Reason
	case waiting:
		return "waits for other tasks", "" // the needs follow
	case stub:
		return "has no spec, so it cannot start; write spec.md in its folder", ""
	case invalid:
		return "invalid, so it cannot start", ""
	case gone:
		return "no longer open on the main branch; spindle serve cleans up", ""
	case over:
		return "closed, the cleanup is under way", ""
	}
	return "", ""
}

// neighbours writes the tasks that this one depends on, and those that depend
// on it.
func (b *board) neighbours(p *page, it *item) {
	var words []string
	needs := b.needs(it.id)
	for _, need := range needs {
		words = append(words, b.needWord(need, it))
	}
	if len(needs) > 0 {
		p.fieldIDs("needs", needs, words)
	}
	if len(it.entry.Holders) > 0 {
		p.fieldIDs("held by", it.entry.Holders, nil)
	}
	if ids := b.neededBy(it.id); len(ids) > 0 {
		tail := ""
		if n := it.entry.Unblocks; n > len(ids) {
			tail = tasks(n) + " with those behind them"
		}
		p.fieldNames("needed by", ids, tail)
	}
}

func (b *board) needWord(need string, of *item) string {
	taskID, _, isCond := task.SplitID(need)
	if isCond {
		if !slices.Contains(b.Graph.OpenNeeds(of.id), need) {
			if of.place == invalid || len(b.Graph.Problems(of.id)) > 0 {
				return "not open"
			}
			return "approved"
		}
		need = taskID
	}
	if _, open := b.Graph.Task(need); !open {
		if of.place == invalid || len(b.Graph.Problems(of.id)) > 0 {
			return "not open"
		}
		return "done"
	}
	switch b.byID[need].place {
	case onPerson:
		return "waits for you"
	case running:
		return "running"
	case ready:
		return "ready"
	case held:
		return "held back"
	case waiting:
		return "waiting"
	case stub:
		return "no spec"
	case invalid:
		return "invalid"
	case gone, over:
		return "closed"
	}
	return "open"
}

// work writes where the work is, and how to look at it.
func (b *board) work(p *page, it *item) {
	r := it.record
	if r == nil {
		return
	}
	if r.Session.ID != "" {
		p.fieldExact("session", r.Session.Harness+" "+r.Session.ID)
	}
	if c := b.Open[it.id]; c != "" {
		p.fieldExact("open it", c)
	}
	if r.Worktree != "" {
		p.fieldExact("worktree", r.Worktree)
	}
	if r.Branch != "" {
		p.fieldExact("branch", r.Branch)
	}
	if r.Candidate != nil && r.Candidate.Ref != "" {
		if ref := r.Candidate.Ref; strings.ContainsFunc(ref, unicode.IsSpace) {
			p.fieldQuote("pull request", ref)
		} else {
			p.fieldExact("pull request", ref)
		}
	}
	if r.Candidate != nil && len(r.Candidate.GateDualNotes) > 0 {
		p.field("changed gates", strings.Join(r.Candidate.GateDualNotes, "; "))
	}
	if r.Review != nil && r.Review.SameVendorNote {
		p.field("review", "same-vendor fresh session (configure another vendor profile for cross-vendor review)")
	}
	if r.Approval.ReviewKey != "" && r.Candidate != nil && r.Approval.ReviewKey == r.Candidate.ReviewKey {
		p.field("approval", "approved by "+r.Approval.By)
	}
	for i, cond := range b.Conditions[it.id] {
		label := ""
		if i == 0 {
			label = "human"
		}
		desc := fmt.Sprintf("%s [%s]: %s", cond.Name, cond.Status, cond.Rule)
		if cond.Part && len(cond.Files) > 0 {
			desc += " (" + strings.Join(cond.Files, ", ") + ")"
		}
		p.fieldQuote(label, desc)
	}
	for i, m := range r.Undelivered() {
		label := ""
		if i == 0 {
			label = "not yet told"
		}
		p.fieldQuote(label, m.Text)
	}
}

func (b *board) events(p *page, events []Event) {
	if len(events) == 0 {
		return
	}
	p.section("last events:")
	var rows [][2]string
	for _, e := range slices.Backward(events[max(0, len(events)-mostEvents):]) {
		when := "unknown time"
		if a, ok := age(b.Now, e.At); ok {
			when = a + " ago"
		}
		what, text := eventWords(e.Event), clean(e.Text)
		switch {
		case what == "":
			what = text
		case text != "":
			what += ": " + text
		}
		rows = append(rows, [2]string{when, what})
	}
	p.rows(2, rows)
}

func (b *board) pendingConditionNames(id string) []string {
	var out []string
	for _, c := range b.Conditions[id] {
		if c.Status == "pending" {
			out = append(out, c.Name)
		}
	}
	return out
}

// commands lists the valid ones. An id that cannot be shown has none.
func (b *board) commands(it *item) []string {
	name, ok := shell(it.id)
	if !ok {
		return nil
	}
	status := []string{"spindle status " + name}
	switch {
	case it.unreadable != nil:
		if b.By == lifecycle.Builder {
			return status
		}
		return append(status, "spindle task reply "+name+` "<text>" --fresh`)
	case it.place == gone, it.closed != nil:
		// The record is out of date. What it allows would act on closed work,
		// or on the open task instead of the closed one.
		return status
	}
	r := lifecycle.Record{State: lifecycle.Planned}
	if it.record != nil {
		r = *it.record
	}
	r.Task = name
	hasApproved := slices.ContainsFunc(b.Conditions[it.id], func(c ConditionStatus) bool {
		return c.Status == "approved" || c.Status == "landed"
	})
	out := lifecycle.ValidCommands(r, b.By, lifecycle.Situation{NeededBy: b.neededBy(it.id), HasApproved: hasApproved})
	if b.By != lifecycle.Builder && (r.State == lifecycle.MergeReady || r.Accepted != "") {
		for _, cond := range b.Conditions[it.id] {
			if cond.Status == "pending" {
				if cn, cok := shell(it.id + "/" + cond.Name); cok {
					cmd := "spindle task approve " + cn
					if !slices.Contains(out, cmd) {
						out = append(out, cmd)
					}
				}
			}
		}
	}
	return out
}

// eventWords says what happened in words for a person.
func eventWords(e lifecycle.Event) string {
	switch e {
	case lifecycle.EventComplete:
		return ""
	case lifecycle.EventDispatch:
		return "chosen to start"
	case lifecycle.EventBranchFound:
		return "found an old branch or worktree"
	case lifecycle.EventLaunch:
		return "a session may start"
	case lifecycle.EventSessionSeen:
		return "the session began to work"
	case lifecycle.EventWorktreeBusy:
		return "an old session did not end"
	case lifecycle.EventSetupFailed:
		return "the setup command failed"
	case lifecycle.EventLaunchFailed:
		return "the session did not start"
	case lifecycle.EventNeedsInput:
		return "the session waits for you"
	case lifecycle.EventFinish:
		return "the agent finished"
	case lifecycle.EventBlock:
		return "the agent asked"
	case lifecycle.EventRejected:
		return "the agent finished, but a check failed"
	case lifecycle.EventIdle:
		return "the agent stopped without finishing or asking"
	case lifecycle.EventLeaseExpired:
		return "no progress for too long"
	case lifecycle.EventSessionLost:
		return "the session ended too early"
	case lifecycle.EventReply:
		return "you replied"
	case lifecycle.EventSpecChanged:
		return "the files of the task changed"
	case lifecycle.EventInputGiven:
		return "you answered in the session"
	case lifecycle.EventConflict:
		return "the work conflicts with the main branch"
	case lifecycle.EventPublishFail:
		return "the pull request could not be opened or closed"
	case lifecycle.EventFolderGone:
		return "the task folder is gone from the main branch"
	case lifecycle.EventClosed:
		return "closed on the main branch"
	case lifecycle.EventGatesPassed:
		return "all gates and checks passed"
	case lifecycle.EventGatesFailed:
		return "a gate or check failed"
	case lifecycle.EventGateError:
		return "a gate or check could not run"
	case lifecycle.EventMainBroken:
		return "the main branch fails the same gates"
	case lifecycle.EventMainMoved:
		return "the main branch moved"
	case lifecycle.EventGatesChanged:
		return "the blocking gates changed on the main branch"
	case lifecycle.EventReviewPassed:
		return "the end review passed"
	case lifecycle.EventFindings:
		return "the end review found issues"
	case lifecycle.EventReviewerLost:
		return "the end reviewer session failed"
	case lifecycle.EventApprove:
		return "you approved the change"
	case lifecycle.EventPartOnMain:
		return "a part landed on the main branch"
	}
	return string(e)
}
