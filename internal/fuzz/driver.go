package fuzz

import (
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/state"
)

// ExitLost is the Outcome exit of a command whose job record is lost.
const ExitLost = -1

// Outcome is the fake harness's result for one step.
type Outcome struct {
	Status model.Status
	// Exit is a command step's exit code; ExitLost means the job record is lost.
	Exit int
	// Writes lists the files the step wrote.
	Writes []string
	// Severity is set on a reviewer's pass-minor (minor) or fail (important).
	Severity report.Severity
	// Accept is a human answer's accept flag.
	Accept bool
	// Late reports an agent that finishes past its deadline.
	Late bool
	// Lost reports an agent whose result never comes back.
	Lost bool
}

// Alphabet selects the faults a Driver may inject. The zero value injects
// none.
type Alphabet struct {
	Lost, Late, Amnesia, Undeclared, Replan, Drop, Narrow, GitFault bool
}

var (
	// Benign injects no fault.
	Benign = Alphabet{}
	// GraphAlphabet holds the faults the graph-level world supports.
	GraphAlphabet = Alphabet{Lost: true, Late: true, Amnesia: true}
	// EngineAlphabet holds every fault.
	EngineAlphabet = Alphabet{Lost: true, Late: true, Amnesia: true, Undeclared: true,
		Replan: true, Drop: true, Narrow: true, GitFault: true}
)

// MutationKind names a change Between makes to the world between passes.
type MutationKind string

// The mutation kinds.
const (
	MutAmnesia  MutationKind = "amnesia"
	MutAdvance  MutationKind = "advance"
	MutDrop     MutationKind = "drop"
	MutNarrow   MutationKind = "narrow"
	MutGitFault MutationKind = "git-fault"
)

// Mutation is one change between passes. The zero value is no change.
type Mutation struct {
	Kind MutationKind
	// Task is the leaf a drop or narrow targets.
	Task model.TaskID
	// By is how far an advance moves the clock.
	By time.Duration
	// Features are the features the loop notes once the mutation applies.
	Features []string
	// Paths are the paths the mutation leaves unowned; the loop notes them
	// under each of Features.
	Paths []string
}

// Driver is the fake harness: it picks every step outcome and mutation from
// its Source. It holds the harness memory (in-flight steps, the write log per
// task, noted features and their paths) and the oracle memory (started steps, dispatched
// leaves) that Run reads and updates.
type Driver struct {
	src *Source
	a   Alphabet

	// inflight lists the steps the harness holds, in start order.
	inflight []model.Step
	// writes logs the files each task wrote.
	writes map[model.TaskID][]string
	// lastWriter maps a file to the task that wrote it last.
	lastWriter map[string]model.TaskID
	// features is the set of noted features.
	features map[string]bool
	// paths maps a noted feature to the paths its faults left unowned.
	paths map[string][]string
	// drawn holds the undeclared files the driver drew for each task.
	drawn map[model.TaskID][]string

	// started holds the ids of steps started and not finished.
	started map[string]bool
	// dispatched holds the leaves whose first implement was ready.
	dispatched map[model.TaskID]bool
}

// NewDriver returns a Driver drawing from src with the faults in a.
func NewDriver(src *Source, a Alphabet) *Driver {
	return &Driver{
		src:        src,
		a:          a,
		writes:     map[model.TaskID][]string{},
		lastWriter: map[string]model.TaskID{},
		features:   map[string]bool{},
		paths:      map[string][]string{},
		drawn:      map[model.TaskID][]string{},
		started:    map[string]bool{},
		dispatched: map[model.TaskID]bool{},
	}
}

// Note records features.
func (d *Driver) Note(features ...string) {
	for _, f := range features {
		d.features[f] = true
	}
}

// NotePaths records feature and the paths its fault left unowned.
func (d *Driver) NotePaths(feature string, paths ...string) {
	d.Note(feature)
	for _, p := range paths {
		if !slices.Contains(d.paths[feature], p) {
			d.paths[feature] = append(d.paths[feature], p)
		}
	}
}

// dropPath takes path back from feature. The feature stays noted.
func (d *Driver) dropPath(feature, path string) {
	if slices.Contains(d.paths[feature], path) {
		d.paths[feature] = slices.DeleteFunc(slices.Clone(d.paths[feature]), func(p string) bool { return p == path })
	}
}

// Adopt adds steps the harness already holds to in-flight and started.
func (d *Driver) Adopt(steps ...model.Step) {
	for _, s := range steps {
		if !slices.ContainsFunc(d.inflight, func(o model.Step) bool { return o.ID == s.ID }) {
			d.inflight = append(d.inflight, s)
		}
		d.started[s.ID] = true
	}
}

// Features returns the noted features, sorted.
func (d *Driver) Features() []string {
	out := make([]string, 0, len(d.features))
	for f := range d.features {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// FeaturePaths returns a copy of the noted paths per feature, each sorted.
func (d *Driver) FeaturePaths() map[string][]string {
	out := make(map[string][]string, len(d.paths))
	for f, ps := range d.paths {
		out[f] = sortedCopy(ps)
	}
	return out
}

// choice is one weighted option of an outcome row.
type choice[T comparable] struct {
	v T
	w int
}

// pick draws one option by weight. The first option takes the zero byte. A
// single option draws nothing.
func pick[T comparable](src *Source, opts []choice[T]) T {
	if len(opts) == 1 {
		return opts[0].v
	}
	total := 0
	for _, o := range opts {
		total += o.w
	}
	r := src.Intn(total)
	for _, o := range opts {
		if r < o.w {
			return o.v
		}
		r -= o.w
	}
	return opts[0].v
}

// pickStatus draws from the row's options that s allows. With none allowed
// it returns the step's first status, or the row's first option.
func (d *Driver) pickStatus(s model.Step, row []choice[model.Status]) model.Status {
	var allowed []choice[model.Status]
	for _, o := range row {
		if len(s.Statuses) == 0 || slices.Contains(s.Statuses, o.v) {
			allowed = append(allowed, o)
		}
	}
	if len(allowed) == 0 {
		if len(s.Statuses) > 0 {
			return s.Statuses[0]
		}
		return row[0].v
	}
	return pick(d.src, allowed)
}

var (
	writerRow = []choice[model.Status]{
		{model.StatusDone, 70}, {model.StatusDoneWithConcerns, 10}, {model.StatusBlockedContext, 6},
		{model.StatusBlockedReasoning, 6}, {model.StatusBlockedDesign, 4}, {model.StatusNeedsContext, 4},
	}
	reviewerRow   = []choice[model.Status]{{model.StatusPass, 70}, {model.StatusPassMinor, 15}, {model.StatusFail, 15}}
	planReviewRow = []choice[model.Status]{{model.StatusPass, 90}, {model.StatusNeedsHuman, 10}}
	controlRow    = []choice[model.Status]{{model.StatusStopped, 70}, {model.StatusAnswered, 30}}
)

// Outcome picks the result of step s under plan p and logs its writes.
func (d *Driver) Outcome(s model.Step, p *plan.Plan) Outcome {
	var o Outcome
	switch s.Kind {
	case model.StepKindAgent:
		o = d.agent(s, p)
	case model.StepKindCommand:
		exits := []choice[int]{{0, 75}, {1, 15}}
		if d.a.Lost {
			exits = append(exits, choice[int]{137, 5}, choice[int]{ExitLost, 5})
		}
		o.Exit = pick(d.src, exits)
	case model.StepKindHuman:
		o.Status = d.pickStatus(s, []choice[model.Status]{{model.StatusAnswered, 1}})
		o.Accept = !d.src.Chance(20)
		// An accepting answer to a question that offers stop is the S17.10
		// stop path: the World and the engine both take it.
		if o.Accept && slices.Contains(s.Actions, graph.ActionStop) {
			d.Note(FeatFixWavesStop)
		}
	case model.StepKindControl:
		o.Status = d.pickStatus(s, controlRow)
		// A stopped chase may leave partial edits, but only of a writer
		// that is still running: a finished agent has exited, and a
		// reviewer never writes. The draw comes first so the guard does
		// not shift later draws.
		if target, ok := strings.CutPrefix(s.ID, "chase/"); ok && o.Status == model.StatusStopped && d.a.Lost && d.src.Chance(30) &&
			d.started[target] && isWriterStep(target) {
			if files := d.targetFiles(target, p); len(files) > 0 {
				o.Writes = files
				d.Note(FeatStoppedWrite)
				d.Wrote(d.targetTask(target), files...)
			}
		}
	case model.StepKindFinish:
		o.Status = d.pickStatus(s, []choice[model.Status]{{model.StatusMerged, 1}})
	case model.StepKindAuto:
		o.Status = d.pickStatus(s, []choice[model.Status]{{model.StatusDone, 1}})
	}
	return o
}

// agent picks an agent step's status, severity, writes and Lost and Late
// flags. A lost step's writes never land, so only a step that is not lost
// logs them.
func (d *Driver) agent(s model.Step, p *plan.Plan) Outcome {
	var o Outcome
	fresh := false
	switch s.Role {
	case model.RoleImplementer, model.RoleFixer:
		o.Status = d.pickStatus(s, writerRow)
		o.Writes, fresh = d.writerFiles(s, p)
	case model.RoleTaskReviewer, model.RoleFinalReviewer, model.RoleRefactorReviewer:
		o.Status = d.pickStatus(s, reviewerRow)
		if o.Status == model.StatusPassMinor {
			o.Severity = report.SeverityMinor
		} else if o.Status == model.StatusFail {
			o.Severity = report.SeverityImportant
		}
	case model.RolePlanReviewer:
		o.Status = d.pickStatus(s, planReviewRow)
	case model.RolePlanConsultant:
		row := []choice[model.Status]{{model.StatusGuidance, 60}, {model.StatusNeedsHuman, 25}}
		if d.a.Replan {
			row = append(row, choice[model.Status]{model.StatusReplan, 15})
		}
		if o.Status = d.pickStatus(s, row); o.Status == model.StatusReplan {
			d.Note(FeatReplan)
		}
	case model.RoleController:
		if _, ok := graph.TaskReplanID(s.ID); ok {
			o.Status = d.pickStatus(s, []choice[model.Status]{{model.StatusReplanned, 1}})
		} else {
			o.Status = d.pickStatus(s, []choice[model.Status]{{model.StatusDone, 1}})
		}
	case model.RoleUIText, model.RoleUIVision:
		o.Status = d.pickStatus(s, reviewerRow[:1])
	}
	o.Lost = d.a.Lost && d.src.Chance(3)
	o.Late = !o.Lost && d.a.Late && d.src.Chance(3)
	if !o.Lost {
		d.Wrote(s.Task, o.Writes...)
		if fresh {
			f := o.Writes[len(o.Writes)-1]
			d.drawn[s.Task] = append(d.drawn[s.Task], f)
			d.NotePaths(FeatUndeclared, f)
			if s.Role == model.RoleFixer {
				d.NotePaths(FeatUndeclaredFix, f)
			}
		}
	}
	return o
}

// writerFiles lists the files an implementer or fixer step writes. fresh
// reports a newly drawn undeclared file.
func (d *Driver) writerFiles(s model.Step, p *plan.Plan) (files []string, fresh bool) {
	if p == nil {
		return nil, false
	}
	if strings.HasPrefix(s.ID, "final/fix-") {
		var all []string
		for _, id := range p.Leaves() {
			for _, f := range p.Tasks[id].Files {
				if !slices.Contains(all, f) {
					all = append(all, f)
				}
			}
		}
		if len(all) == 0 {
			return nil, false
		}
		return []string{all[d.src.Intn(len(all))]}, false
	}
	if rest, ok := strings.CutPrefix(s.ID, "parent-"); ok {
		parent, _, _ := strings.Cut(rest, "/")
		if leaf := firstLeaf(p, model.TaskID(parent)); leaf != nil && len(leaf.Files) > 0 {
			return []string{leaf.Files[0]}, false
		}
		return nil, false
	}
	t := p.Tasks[s.Task]
	if t == nil {
		return nil, false
	}
	files = slices.Clone(t.Files)
	// The undeclared files the driver drew for the task that no replan
	// declared yet are written again, and no new file is drawn, so Declare
	// can absorb them. A file a narrow removed is not rewritten.
	var pending []string
	for _, f := range d.drawn[s.Task] {
		if !slices.Contains(t.Files, f) {
			pending = append(pending, f)
		}
	}
	if len(pending) > 0 {
		return append(files, pending...), false
	}
	if d.a.Undeclared && len(t.Children) == 0 && len(t.Files)+1 <= maxDeclared && d.src.Chance(8) {
		if free := d.undeclared(p); len(free) > 0 {
			return append(files, free[d.src.Intn(len(free))]), true
		}
	}
	return files, false
}

// firstLeaf descends from id through first children to a leaf.
func firstLeaf(p *plan.Plan, id model.TaskID) *plan.Task {
	t := p.Tasks[id]
	for t != nil && len(t.Children) > 0 {
		t = p.Tasks[t.Children[0]]
	}
	return t
}

// undeclared lists the Pool files that no plan leaf declares and no task
// wrote, in Pool order.
func (d *Driver) undeclared(p *plan.Plan) []string {
	var free []string
	for _, f := range Pool {
		held := false
		for _, id := range p.Leaves() {
			held = held || slices.Contains(p.Tasks[id].Files, f)
		}
		for _, w := range d.writes {
			held = held || slices.Contains(w, f)
		}
		if !held {
			free = append(free, f)
		}
	}
	return free
}

// targetTask returns the task of the step a chase targets: the in-flight
// step's task, or the id parsed from a "task-<id>/" step id.
func (d *Driver) targetTask(target string) model.TaskID {
	for _, s := range d.inflight {
		if s.ID == target && s.Task != "" {
			return s.Task
		}
	}
	if rest, ok := strings.CutPrefix(target, "task-"); ok {
		id, _, _ := strings.Cut(rest, "/")
		return model.TaskID(id)
	}
	return ""
}

// targetFiles returns the declared files of the task a chase targets.
func (d *Driver) targetFiles(target string, p *plan.Plan) []string {
	if p == nil {
		return nil
	}
	if t := p.Tasks[d.targetTask(target)]; t != nil {
		return slices.Clone(t.Files)
	}
	return nil
}

// isWriterStep reports an implement or fix step id: the steps whose agent
// writes files.
func isWriterStep(id string) bool {
	last := id[strings.LastIndex(id, "/")+1:]
	return last == "implement" || strings.HasPrefix(last, "fix-")
}

// Wrote logs that task wrote files. Outcome logs its own writes; a scenario
// that finishes steps by hand logs them itself.
func (d *Driver) Wrote(task model.TaskID, files ...string) {
	if task == "" || len(files) == 0 {
		return
	}
	for _, f := range files {
		d.lastWriter[f] = task
		if !slices.Contains(d.writes[task], f) {
			d.writes[task] = append(d.writes[task], f)
		}
	}
}

// Between picks at most one mutation to apply before the next pass. Each
// kind is gated by its Alphabet flag, except advance.
func (d *Driver) Between(p *plan.Plan, run *state.RunState, cfg *config.Config) Mutation {
	if d.a.Amnesia && d.src.Chance(3) {
		return Mutation{Kind: MutAmnesia, Features: []string{FeatAmnesia}}
	}
	leaves := p.Leaves()
	if d.a.Drop && len(leaves) >= 2 {
		var open []model.TaskID
		for _, id := range leaves {
			if it := run.Items[id]; it == nil || !it.Committed {
				open = append(open, id)
			}
		}
		if len(open) > 0 && d.src.Chance(8) {
			id := open[d.src.Intn(len(open))]
			// A pending file that only waited for this leaf loses its owner too.
			paths := slices.Clone(d.writes[id])
			for _, f := range p.Tasks[id].Files {
				if _, ok := run.PendingBases[f]; ok && !slices.Contains(paths, f) {
					paths = append(paths, f)
				}
			}
			return Mutation{Kind: MutDrop, Task: id, Features: []string{FeatDrop}, Paths: paths}
		}
	}
	if d.a.Narrow {
		var wide []model.TaskID
		for _, id := range leaves {
			if it := run.Items[id]; len(p.Tasks[id].Files) >= 2 && (it == nil || !it.Committed) {
				wide = append(wide, id)
			}
		}
		if len(wide) > 0 && d.src.Chance(8) {
			// Scenario.Narrow removes the leaf's last file.
			id := wide[d.src.Intn(len(wide))]
			files := p.Tasks[id].Files
			return Mutation{Kind: MutNarrow, Task: id, Features: []string{FeatNarrow}, Paths: files[len(files)-1:]}
		}
	}
	if d.a.GitFault && len(run.PendingBases) > 0 && d.src.Chance(3) {
		return Mutation{Kind: MutGitFault, Features: []string{FeatGitFault}}
	}
	if d.src.Chance(5) {
		return Mutation{Kind: MutAdvance, By: idleAdvance(cfg)}
	}
	return Mutation{}
}
