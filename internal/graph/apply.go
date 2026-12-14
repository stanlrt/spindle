package graph

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// ItemPhase is where a plan task stands in its lifecycle. ItemState has no
// phase field, so PhaseOf derives it from the run's step records.
type ItemPhase string

const (
	PhasePending      ItemPhase = "pending"
	PhaseImplementing ItemPhase = "implementing"
	PhaseChecking     ItemPhase = "checking"
	PhaseReviewing    ItemPhase = "reviewing"
	PhaseCommitting   ItemPhase = "committing"
	PhaseFixing       ItemPhase = "fixing"
	PhaseConsulting   ItemPhase = "consulting"
	PhaseReplanning   ItemPhase = "replanning"
	PhaseNeedsHuman   ItemPhase = "needs-human"
	PhaseCommitted    ItemPhase = "committed"
)

// ItemPhases lists every phase in lifecycle order.
func ItemPhases() []ItemPhase {
	return []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted}
}

// Event is something that happens to a work item: a finished step with a
// status, or a promotion.
type Event string

const (
	EventWriterDone             Event = "writer-done"
	EventWriterBlockedContext   Event = "writer-blocked-context"
	EventWriterBlockedReasoning Event = "writer-blocked-reasoning"
	EventWriterBlockedDesign    Event = "writer-blocked-design"
	EventCheckPass              Event = "check-pass"
	EventCheckFail              Event = "check-fail"
	EventReviewPass             Event = "review-pass"
	EventReviewPassMinor        Event = "review-pass-minor"
	EventReviewFail             Event = "review-fail"
	EventConsultReplan          Event = "consult-replan"
	EventConsultGuidance        Event = "consult-guidance"
	EventConsultNeedsHuman      Event = "consult-needs-human"
	EventCommit                 Event = "commit"
	EventPromote                Event = "promote"
	EventReplanned              Event = "replanned"
	EventHumanAnswered          Event = "human-answered"
)

// Events lists every event.
func Events() []Event {
	return []Event{EventWriterDone, EventWriterBlockedContext, EventWriterBlockedReasoning,
		EventWriterBlockedDesign, EventCheckPass, EventCheckFail, EventReviewPass,
		EventReviewPassMinor, EventReviewFail, EventConsultReplan, EventConsultGuidance,
		EventConsultNeedsHuman, EventCommit, EventPromote, EventReplanned, EventHumanAnswered}
}

// applyCtx is what guards and effects see: the run, the finished record, the
// item and the ledger events produced so far.
type applyCtx struct {
	run    *state.RunState
	rec    *state.StepRecord
	rep    *report.Report
	cfg    *config.Config
	task   model.TaskID
	it     *state.ItemState
	from   ItemPhase
	reason string
	// files are the leaf's files; they select its path-scoped ladders.
	files  []string
	events []state.LedgerEvent
}

func (c *applyCtx) log(kind, text string) {
	step := ""
	if c.rec != nil {
		step = c.rec.ID
	}
	c.events = append(c.events, state.LedgerEvent{Kind: kind, Step: step, Task: c.task, Text: text})
}

// Guard decides between rows with the same From and Event. It reads the
// state before the row's effects run. Name is its label in the diagram.
type Guard struct {
	Name string
	Fn   func(*applyCtx) bool
}

// Effect is a named state change or ledger event a transition performs.
type Effect struct {
	Name string
	Fn   func(*applyCtx)
}

// Transition is one row of the item lifecycle table. Rows with the same From
// and Event are tried in order; the last of such a group has no guard.
type Transition struct {
	From    ItemPhase
	Event   Event
	Guard   Guard
	To      ItemPhase
	Actions []Effect
}

// Guards. They compute the state the row's effects will produce.

func ladderLen(c *applyCtx, role model.Role) int { return len(c.cfg.Ladder(role, c.files)) }

// roomAfter reports whether a fix round remains once the item is at tier
// with rounds counted.
// A fix step runs on the fixer ladder, clamped to its last rung, so an item
// whose tier the longer implementer ladder raised past it still gets fix
// rounds; escalating beyond the last rung is what leaves none.
func roomAfter(c *applyCtx, tier, rounds int, escalating bool) bool {
	fixer := ladderLen(c, model.RoleFixer)
	return fixer > 0 && (!escalating || tier+1 < fixer) && rounds <= c.cfg.Thresholds.MaxFixRounds
}

var (
	guardRoomAfterReviewFail = Guard{"fix round remains", func(c *applyCtx) bool {
		return roomAfter(c, c.it.Tier, c.it.Rounds+1, c.it.FailedAtTier+1 >= 2)
	}}
	guardRoomAfterCheckFail = Guard{"fix round remains", func(c *applyCtx) bool {
		return roomAfter(c, c.it.Tier, c.it.Rounds+1, false)
	}}
	guardRungLeft = Guard{"rung left", func(c *applyCtx) bool {
		role := model.RoleImplementer
		if c.from == PhaseFixing {
			role = model.RoleFixer
		}
		return c.it.Tier+1 < ladderLen(c, role)
	}}
)

// Effects.

var (
	effReviewFail = Effect{"rounds++, failed++", func(c *applyCtx) {
		c.it.Rounds++
		c.it.FailedAtTier++
	}}
	effCheckFail = Effect{"rounds++", func(c *applyCtx) { c.it.Rounds++ }}
	// effNoteRepeatCheck runs before effCheckFail: it reads the round the
	// previous fix belonged to.
	effNoteRepeatCheck = Effect{"note repeated check failure", func(c *applyCtx) {
		prev := c.run.Steps[TaskFixStep(c.task, c.it.Rounds)]
		if c.it.Rounds < 1 || prev == nil || prev.Tier != c.it.Tier {
			return
		}
		// A fix from before the latest guidance or human answer belongs to
		// the old round count.
		for _, id := range []string{TaskStep(c.task, "consultant"), HumanTaskStep("consultant", c.task)} {
			if r := c.run.Steps[id]; r != nil && r.State == state.StepDone && !prev.Ended.After(r.Ended) {
				return
			}
		}
		if slices.ContainsFunc(prev.Inputs, func(p string) bool { return strings.HasSuffix(p, ".log") }) {
			c.log(state.KindNote, fmt.Sprintf("code check failed twice at tier %d", c.it.Tier))
		}
	}}
	effEscalateAtTwo = Effect{"escalate after 2 failed reviews", func(c *applyCtx) {
		if c.it.FailedAtTier >= 2 {
			c.escalate("two failed reviews")
		}
	}}
	// effClampFixTier runs last on a row into fixing: the fix step's tier is
	// the fixer ladder's last rung at most, so a tier at or past the ladder
	// length means a failure on the last rung.
	effClampFixTier = Effect{"clamp tier to fixer ladder", func(c *applyCtx) {
		if top := ladderLen(c, model.RoleFixer) - 1; top >= 0 {
			c.it.Tier = min(c.it.Tier, top)
		}
	}}
	effEscalate     = Effect{"escalate", func(c *applyCtx) { c.escalate("blocked for reasoning") }}
	effContextRound = Effect{"context rounds++", func(c *applyCtx) { c.it.ContextRounds++ }}
	effRecordWriter = Effect{"record writer", func(c *applyCtx) {
		c.it.LastWriter = c.rec.AgentID
		c.it.LastWriterTier = c.it.Tier
	}}
	effRecordMinor   = Effect{"record minor findings", func(c *applyCtx) { c.recordMinor() }}
	effConsultReplan = Effect{"replan", func(c *applyCtx) {
		c.it.Replan = "consultant"
		c.log(state.KindConsultant, "replan")
	}}
	effConsultGuidance = Effect{"reset rounds, clamp tier", func(c *applyCtx) {
		c.resetAfterGuidance()
		c.log(state.KindConsultant, "guidance")
	}}
	// effHumanAnswered resets like guidance when the human answered a cap hit.
	effHumanAnswered = Effect{"answer acts as guidance", func(c *applyCtx) {
		if strings.HasPrefix(c.rec.ID, HumanPrefix+"consultant-") {
			c.resetAfterGuidance()
		}
	}}
	effConsultHuman = Effect{"log needs-human", func(c *applyCtx) { c.log(state.KindConsultant, "needs-human") }}
	effCommit       = Effect{"reset counters, committed", func(c *applyCtx) {
		c.it.Tier, c.it.FailedAtTier, c.it.Rounds, c.it.ContextRounds = 0, 0, 0, 0
		c.it.Committed = true
		c.it.BaseTree = ""
	}}
	effPromote = Effect{"set replan reason", func(c *applyCtx) {
		c.it.Replan = c.reason
		c.log(state.KindPromotion, c.reason)
	}}
	effClearReplan = Effect{"clear replan", func(c *applyCtx) { c.it.Replan = "" }}
)

// resetAfterGuidance gives the item a fresh start: rounds and failed reviews
// back to zero, tier clamped to the top rung of the writer ladders.
func (c *applyCtx) resetAfterGuidance() {
	c.it.Rounds, c.it.FailedAtTier = 0, 0
	top := min(ladderLen(c, model.RoleImplementer), ladderLen(c, model.RoleFixer)) - 1
	c.it.Tier = max(0, min(c.it.Tier, top))
}

func (c *applyCtx) escalate(why string) {
	from := c.it.Tier
	c.it.Tier++
	c.it.FailedAtTier = 0
	c.log(state.KindEscalation, fmt.Sprintf("tier %d -> %d: %s", from, c.it.Tier, why))
}

// recordMinor adds the report path to MinorFindings when the report has a
// minor finding.
func (c *applyCtx) recordMinor() {
	if c.rep == nil || !c.rep.Has(report.SeverityMinor) {
		return
	}
	path := c.rec.Report
	if path == "" {
		path = c.rec.ID
	}
	if !slices.Contains(c.run.MinorFindings, path) {
		c.run.MinorFindings = append(c.run.MinorFindings, path)
	}
	c.log(state.KindMinor, path)
}

// lifecycle is the item lifecycle table. Decide stays a function over state;
// only these transitions of ItemState are declared here.
var lifecycle = buildLifecycle()

func buildLifecycle() []Transition {
	var t []Transition
	add := func(from ItemPhase, ev Event, g Guard, to ItemPhase, fx ...Effect) {
		t = append(t, Transition{From: from, Event: ev, Guard: g, To: to, Actions: fx})
	}
	none := Guard{}
	for _, w := range []ItemPhase{PhaseImplementing, PhaseFixing} {
		add(w, EventWriterDone, none, PhaseChecking, effRecordWriter)
		add(w, EventWriterBlockedContext, none, w, effContextRound)
		add(w, EventWriterBlockedReasoning, guardRungLeft, w, effEscalate)
		add(w, EventWriterBlockedReasoning, none, PhaseConsulting, effEscalate)
		add(w, EventWriterBlockedDesign, none, PhaseConsulting)
	}
	add(PhaseChecking, EventCheckPass, none, PhaseReviewing)
	add(PhaseChecking, EventCheckFail, guardRoomAfterCheckFail, PhaseFixing, effNoteRepeatCheck, effCheckFail, effClampFixTier)
	add(PhaseChecking, EventCheckFail, none, PhaseConsulting, effNoteRepeatCheck, effCheckFail)
	add(PhaseReviewing, EventReviewPass, none, PhaseCommitting, effRecordMinor)
	add(PhaseReviewing, EventReviewPassMinor, none, PhaseCommitting, effRecordMinor)
	add(PhaseReviewing, EventReviewFail, guardRoomAfterReviewFail, PhaseFixing, effReviewFail, effRecordMinor, effEscalateAtTwo, effClampFixTier)
	add(PhaseReviewing, EventReviewFail, none, PhaseConsulting, effReviewFail, effRecordMinor, effEscalateAtTwo)
	add(PhaseConsulting, EventConsultReplan, none, PhaseReplanning, effConsultReplan)
	add(PhaseConsulting, EventConsultGuidance, none, PhaseImplementing, effConsultGuidance)
	add(PhaseConsulting, EventConsultNeedsHuman, none, PhaseNeedsHuman, effConsultHuman)
	add(PhaseCommitting, EventCommit, none, PhaseCommitted, effCommit)
	for _, p := range []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseFixing, PhaseConsulting, PhaseNeedsHuman} {
		add(p, EventPromote, none, PhaseReplanning, effPromote)
	}
	add(PhaseReplanning, EventReplanned, none, PhasePending, effClearReplan)
	add(PhaseNeedsHuman, EventHumanAnswered, none, PhasePending, effHumanAnswered)
	return t
}

// Lifecycle returns the transition table rows in table order.
func Lifecycle() []Transition { return slices.Clone(lifecycle) }

var (
	notWriterPhases = []ItemPhase{PhasePending, PhaseChecking, PhaseReviewing, PhaseCommitting,
		PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted}
	notCheckPhases = []ItemPhase{PhasePending, PhaseImplementing, PhaseReviewing, PhaseCommitting,
		PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted}
	notReviewPhases = []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseCommitting,
		PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted}
	notConsultPhases = []ItemPhase{PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseFixing, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted}
)

// rejected lists every (phase, event) pair the table does not define. Apply
// derives the phase from the finished step's own kind, so only Promote can
// reach a rejected pair; it logs a note and changes nothing.
var rejected = map[Event][]ItemPhase{
	EventWriterDone:             notWriterPhases,
	EventWriterBlockedContext:   notWriterPhases,
	EventWriterBlockedReasoning: notWriterPhases,
	EventWriterBlockedDesign:    notWriterPhases,
	EventCheckPass:              notCheckPhases,
	EventCheckFail:              notCheckPhases,
	EventReviewPass:             notReviewPhases,
	EventReviewPassMinor:        notReviewPhases,
	EventReviewFail:             notReviewPhases,
	EventConsultReplan:          notConsultPhases,
	EventConsultGuidance:        notConsultPhases,
	EventConsultNeedsHuman:      notConsultPhases,
	EventCommit: {PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseNeedsHuman, PhaseCommitted},
	EventPromote: {PhaseReplanning, PhaseCommitted},
	EventReplanned: {PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseFixing, PhaseConsulting, PhaseNeedsHuman, PhaseCommitted},
	EventHumanAnswered: {PhasePending, PhaseImplementing, PhaseChecking, PhaseReviewing,
		PhaseCommitting, PhaseFixing, PhaseConsulting, PhaseReplanning, PhaseCommitted},
}

// RejectedError returns the error for a pair the table lists as rejected, and
// nil for any other pair.
func RejectedError(from ItemPhase, ev Event) error {
	if slices.Contains(rejected[ev], from) {
		return fmt.Errorf("graph: event %s is not allowed in phase %s", ev, from)
	}
	return nil
}

// lookup returns the first row for (from, ev) whose guard holds.
func lookup(from ItemPhase, ev Event, c *applyCtx) (*Transition, error) {
	if err := RejectedError(from, ev); err != nil {
		return nil, err
	}
	for i := range lifecycle {
		tr := &lifecycle[i]
		if tr.From == from && tr.Event == ev && (tr.Guard.Fn == nil || tr.Guard.Fn(c)) {
			return tr, nil
		}
	}
	return nil, fmt.Errorf("graph: no transition for event %s in phase %s", ev, from)
}

func (c *applyCtx) fire(ev Event) {
	tr, err := lookup(c.from, ev, c)
	if err != nil {
		c.log(state.KindNote, err.Error())
		return
	}
	for _, e := range tr.Actions {
		e.Fn(c)
	}
}

// Step parts of a task step id, and the maps from a reported status to the
// lifecycle event.
var (
	writerEvents = map[model.Status]Event{
		model.StatusDone:             EventWriterDone,
		model.StatusDoneWithConcerns: EventWriterDone,
		model.StatusBlockedContext:   EventWriterBlockedContext,
		model.StatusNeedsContext:     EventWriterBlockedContext,
		model.StatusBlockedReasoning: EventWriterBlockedReasoning,
		model.StatusBlockedDesign:    EventWriterBlockedDesign,
	}
	checkEvents = map[model.Status]Event{
		model.StatusPass: EventCheckPass,
		model.StatusFail: EventCheckFail,
	}
	reviewEvents = map[model.Status]Event{
		model.StatusPass:      EventReviewPass,
		model.StatusPassMinor: EventReviewPassMinor,
		model.StatusFail:      EventReviewFail,
	}
	consultEvents = map[model.Status]Event{
		model.StatusReplan:     EventConsultReplan,
		model.StatusGuidance:   EventConsultGuidance,
		model.StatusNeedsHuman: EventConsultNeedsHuman,
	}
)

// stepPart splits a step id of a task into the task and the part naming its
// role in the lifecycle: implement, fix, code-check, review, consultant,
// replan, commit, human-consultant or human-context.
func stepPart(rec *state.StepRecord) (model.TaskID, string, bool) {
	id := rec.ID
	if rest, ok := strings.CutPrefix(id, TaskPrefix); ok && rec.Task != "" {
		if part, ok := strings.CutPrefix(rest, string(rec.Task)+"/"); ok {
			if strings.HasPrefix(part, "fix-") {
				return rec.Task, "fix", true
			}
			return rec.Task, part, true
		}
	}
	for _, kind := range []string{"consultant", "context"} {
		if strings.HasPrefix(id, HumanPrefix+kind+"-") && rec.Task != "" && id == HumanTaskStep(kind, rec.Task) {
			return rec.Task, "human-" + kind, true
		}
	}
	return "", "", false
}

// partPhase is the phase an item is in while the step of the part runs.
var partPhase = map[string]ItemPhase{
	"implement":        PhaseImplementing,
	"fix":              PhaseFixing,
	"code-check":       PhaseChecking,
	"review":           PhaseReviewing,
	"consultant":       PhaseConsulting,
	"replan":           PhaseReplanning,
	"commit":           PhaseCommitting,
	"human-consultant": PhaseNeedsHuman,
	"human-context":    PhaseNeedsHuman,
}

// eventFor maps a finished step of a part and its status to an event.
func eventFor(part string, status model.Status) (Event, bool) {
	var ev Event
	var ok bool
	switch part {
	case "implement", "fix":
		ev, ok = writerEvents[status]
	case "code-check":
		ev, ok = checkEvents[status]
	case "review":
		ev, ok = reviewEvents[status]
	case "consultant":
		ev, ok = consultEvents[status]
	case "commit":
		return EventCommit, true
	case "replan":
		if status == model.StatusReplanned {
			return EventReplanned, true
		}
	case "human-consultant", "human-context":
		if status == model.StatusAnswered {
			return EventHumanAnswered, true
		}
	}
	return ev, ok
}

// PhaseOf derives a task's phase from the run's records. It is the single
// place that turns records into a phase: a running step puts the item in that
// step's phase; otherwise the latest finished step says what comes next.
func PhaseOf(run *state.RunState, task model.TaskID) ItemPhase {
	if it := run.Items[task]; it != nil {
		if it.Committed {
			return PhaseCommitted
		}
		if it.Replan != "" {
			return PhaseReplanning
		}
	}
	var latest *state.StepRecord
	var latestPart string
	for _, id := range sortedIDs(run.Steps) {
		r := run.Steps[id]
		t, part, ok := stepPart(r)
		if !ok || t != task {
			continue
		}
		if r.State == state.StepRunning {
			return partPhase[part]
		}
		if r.State == state.StepDone && (latest == nil || !r.Ended.Before(latest.Ended)) {
			latest, latestPart = r, part
		}
	}
	if latest == nil {
		return PhasePending
	}
	return phaseAfter(latestPart, latest.Status)
}

// phaseAfter is the phase that follows a finished step of a part.
func phaseAfter(part string, status model.Status) ItemPhase {
	ev, ok := eventFor(part, status)
	if !ok {
		return PhasePending
	}
	switch ev {
	case EventWriterDone:
		return PhaseChecking
	case EventCheckPass:
		return PhaseReviewing
	case EventWriterBlockedContext, EventWriterBlockedReasoning:
		return partPhase[part]
	case EventWriterBlockedDesign:
		return PhaseConsulting
	case EventCheckFail, EventReviewFail:
		return PhaseFixing
	case EventReviewPass, EventReviewPassMinor:
		return PhaseCommitting
	case EventConsultReplan:
		return PhaseReplanning
	case EventConsultGuidance:
		return PhaseImplementing
	case EventConsultNeedsHuman:
		return PhaseNeedsHuman
	case EventCommit:
		return PhaseCommitted
	case EventReplanned, EventHumanAnswered, EventPromote:
		return PhasePending
	}
	return PhasePending
}

func sortedIDs(steps map[string]*state.StepRecord) []string {
	ids := make([]string, 0, len(steps))
	for id := range steps {
		if !state.Archived(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func itemOf(run *state.RunState, task model.TaskID) *state.ItemState {
	if run.Items == nil {
		run.Items = map[model.TaskID]*state.ItemState{}
	}
	if run.Items[task] == nil {
		run.Items[task] = &state.ItemState{}
	}
	return run.Items[task]
}

// Apply changes the run for a finished step and returns the ledger events
// (without times). It is the only code that changes ItemState, MinorFindings,
// FixWaves and PlanReviews. rep is the parsed report, nil for steps without
// one. files are the finished step's leaf files (plan task Files; nil for a
// step without a leaf): ladders are looked up with them, so a path override
// of the fixer or implementer ladder applies. The engine calls it once per
// finished record.
func Apply(run *state.RunState, rec *state.StepRecord, rep *report.Report, cfg *config.Config, files []string) []state.LedgerEvent {
	c := &applyCtx{run: run, rec: rec, rep: rep, cfg: cfg, files: files}
	applyRunLevel(c)
	task, part, ok := stepPart(rec)
	if !ok {
		return c.events
	}
	c.task, c.it, c.from = task, itemOf(run, task), partPhase[part]
	ev, ok := eventFor(part, rec.Status)
	if !ok {
		c.log(state.KindNote, fmt.Sprintf("graph: status %q is not valid for %s", rec.Status, rec.ID))
		return c.events
	}
	c.fire(ev)
	return c.events
}

// applyRunLevel handles the records that are not item transitions: plan
// review, fix waves and final reviews.
func applyRunLevel(c *applyCtx) {
	id := c.rec.ID
	switch {
	case id == PlanReviewStep:
		c.run.PlanReviews++
	case id == HumanFixWavesStep && c.rec.Status == model.StatusAnswered && c.rec.Accept:
		for _, p := range c.run.MinorFindings {
			c.log(state.KindMinor, "accepted "+p)
		}
		c.run.MinorFindings = nil
	case strings.HasPrefix(id, HumanParentPrefix) && c.rec.Status == model.StatusAnswered && c.rec.Accept:
		c.log(state.KindNote, "accepted the failing integration check of "+strings.TrimPrefix(id, HumanPrefix))
	case strings.HasPrefix(id, HumanPrefix+"auto-") && c.rec.Status == model.StatusAnswered:
		delete(c.run.AutoFailures, strings.TrimPrefix(id, HumanPrefix+"auto-"))
	case IsFinalFix(id):
		if c.rec.Status == model.StatusDone || c.rec.Status == model.StatusDoneWithConcerns {
			c.run.FixWaves++
			c.run.MinorFindings = slices.DeleteFunc(slices.Clone(c.run.MinorFindings), func(p string) bool {
				return slices.Contains(c.rec.Inputs, p)
			})
		}
	case IsFinalReview(id):
		// pass is included so Apply stays total: report.Validate refuses
		// pass with findings, so done never delivers that case today.
		switch c.rec.Status {
		case model.StatusPass, model.StatusPassMinor, model.StatusFail:
			c.recordMinor()
		case model.StatusDone, model.StatusDoneWithConcerns,
			model.StatusBlockedContext, model.StatusBlockedReasoning,
			model.StatusBlockedDesign, model.StatusNeedsContext,
			model.StatusFixed, model.StatusNeedsHuman,
			model.StatusReplan, model.StatusGuidance, model.StatusReplanned,
			model.StatusAnswered, model.StatusStopped,
			model.StatusMerged, model.StatusAbandoned:
			// No action for these statuses.
		}
	}
}

// Promote sends a running task back to the plan: the size check found it too
// big or it touched undeclared files. It goes through the lifecycle table as
// the promote event.
func Promote(run *state.RunState, task model.TaskID, reason string) []state.LedgerEvent {
	c := &applyCtx{run: run, task: task, it: itemOf(run, task), reason: reason}
	c.from = PhaseOf(run, task)
	c.fire(EventPromote)
	return c.events
}

// deciderMoves are phase changes that Decide makes by emitting a step, with
// no finished step to apply. The diagram draws them dashed; they are not
// table rows.
var deciderMoves = []struct {
	From, To ItemPhase
	Label    string
}{
	{PhasePending, PhaseImplementing, "dispatch: Decide emits the implement step"},
	{PhaseImplementing, PhaseNeedsHuman, "context rounds over the cap: Decide emits human/context"},
	{PhaseFixing, PhaseNeedsHuman, "cap hit again after guidance: Decide emits human/consultant"},
}

// ItemLifecycleD2 renders the lifecycle table as a D2 diagram.
func ItemLifecycleD2() string {
	var b strings.Builder
	b.WriteString("vars: {d2-config: {layout-engine: tala; pad: 10}}\n\ndirection: right\n\n")
	for _, p := range ItemPhases() {
		fmt.Fprintf(&b, "%q\n", string(p))
	}
	b.WriteString("\n")
	for _, m := range deciderMoves {
		fmt.Fprintf(&b, "%q -> %q: \"%s\" {style: {stroke-dash: 4}}\n", string(m.From), string(m.To), m.Label)
	}
	b.WriteString("\n")
	for _, tr := range lifecycle {
		label := string(tr.Event)
		if tr.Guard.Name != "" {
			label += "\\n[" + tr.Guard.Name + "]"
		}
		if len(tr.Actions) > 0 {
			names := make([]string, len(tr.Actions))
			for i, a := range tr.Actions {
				names[i] = a.Name
			}
			label += "\\n/ " + strings.Join(names, ", ")
		}
		fmt.Fprintf(&b, "%q -> %q: \"%s\"\n", string(tr.From), string(tr.To), label)
	}
	return b.String()
}
