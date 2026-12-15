package graph

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
	"github.com/stanlrt/spindle/internal/state"
)

// traitTests is the trait of test files (S8.1): such a file is granted
// outright (S11.4).
const traitTests = "tests"

// FactEvents turns the facts of in into the fact events of one chart pass
// (S17.3, D31), given what the chart already reacted to. It is pure: it
// returns the events and the ChartSeen to store after them, and never changes
// in or seen.
//
// The events come in the S17.3 order: edit-step-started (by step id),
// plan-edited, edit-step-done (by step id), step-done (by end time, then step
// id).
//
//   - edit-step-started: a non-archived task-<id>/replan record that is
//     running, or done and unseen, and is not in seen.ReplanSteps. The step
//     joins next.ReplanSteps.
//   - plan-edited: level-triggered, so it fires on every call while the live
//     plan is known (PlanFacts.LiveHash set and PlanFacts.Live parsed), has no
//     problems, differs from the adopted hash Run.PlanHash, and
//     plan.Classify(in.Plan, Live) is not none, or the adopted text is
//     unknown (PlanFacts.AdoptedUnknown), which makes the change structural
//     (S17.8). Kind is the change kind; Grantable is set for files-added
//     when every added file meets the S11.4 grant cases. It never changes
//     next.
//   - edit-step-done: a step of next.ReplanSteps (one added in this call
//     included) whose live record is no longer running. Changed is set when
//     the live hash is known and differs from Run.PlanHash; Valid when the live
//     plan has no known problem. The step leaves next.ReplanSteps.
//   - step-done: a done, non-archived record that is unseen: not in seen.Done,
//     or seen with another end time (a re-run). next.Done records its end time.
//
// So a replan that finished with no call in between yields edit-step-started,
// plan-edited and edit-step-done in one call (S17.3, N1).
//
// Staleness, dirty paths, plan problems and the plan-commit failure are not
// events: the region guards read them (S17.3).
//
// A first call with an empty seen returns step-done for every done record.
// Callers pass the seen that recovery derives for a run that has records
// (recovery), not an empty one.
func FactEvents(in Input, seen state.ChartSeen) (evs []RunEvent, next state.ChartSeen) {
	next = state.ChartSeen{
		Done:        maps.Clone(seen.Done),
		ReplanSteps: slices.Clone(seen.ReplanSteps),
	}
	unseen := func(r *state.StepRecord) bool {
		end, ok := seen.Done[r.ID]
		return !ok || !end.Equal(r.Ended)
	}
	steps := sortedIDs(in.Run.Steps)

	// edit-step-started, by step id.
	for _, key := range steps {
		r := in.Run.Steps[key]
		if !isTaskReplan(key) || slices.Contains(next.ReplanSteps, key) {
			continue
		}
		if r.State == state.StepRunning || (r.State == state.StepDone && unseen(r)) {
			next.ReplanSteps = append(next.ReplanSteps, key)
			evs = append(evs, RunEvent{Name: EvEditStepStarted, Step: key})
		}
	}

	// plan-edited.
	pf := in.PlanFacts
	if pf.LiveHash != "" && pf.Live != nil && len(pf.LiveErrs) == 0 && pf.LiveHash != in.Run.PlanHash {
		if ch := classifyAdopted(in, pf.Live); ch.Kind != plan.ChangeNone {
			ev := RunEvent{Name: EvPlanEdited, Kind: ch.Kind}
			if ch.Kind == plan.ChangeFilesAdded {
				ev.Grantable = grantable(in, ch.Added)
			}
			evs = append(evs, ev)
		}
	}

	// edit-step-done, by step id.
	changed := pf.LiveHash != "" && pf.LiveHash != in.Run.PlanHash
	valid := len(pf.LiveErrs) == 0 && (pf.LiveHash == "" || pf.Live != nil)
	ended := []string{}
	for _, id := range next.ReplanSteps {
		if r := in.Run.Steps[id]; r == nil || r.State != state.StepRunning {
			ended = append(ended, id)
		}
	}
	slices.Sort(ended)
	for _, id := range ended {
		evs = append(evs, RunEvent{Name: EvEditStepDone, Step: id, Changed: changed, Valid: valid})
	}
	next.ReplanSteps = slices.DeleteFunc(next.ReplanSteps, func(id string) bool { return slices.Contains(ended, id) })
	if len(next.ReplanSteps) == 0 {
		next.ReplanSteps = nil
	}

	// step-done, by end time, then step id.
	var done []*state.StepRecord
	for _, key := range steps {
		if r := in.Run.Steps[key]; r.State == state.StepDone && unseen(r) {
			done = append(done, r)
		}
	}
	slices.SortStableFunc(done, func(a, b *state.StepRecord) int { return a.Ended.Compare(b.Ended) })
	for _, r := range done {
		if next.Done == nil {
			next.Done = map[string]time.Time{}
		}
		next.Done[r.ID] = r.Ended
		evs = append(evs, RunEvent{Name: EvStepDone, Step: r.ID, Status: r.Status})
	}
	return evs, next
}

// isTaskReplan reports whether id is task-<id>/replan (TaskReplanID).
func isTaskReplan(id string) bool {
	_, ok := TaskReplanID(id)
	return ok
}

// grantable reports whether every added file meets an S11.4 grant case: it
// has the tests trait, or it sits in a directory that holds one of the task's
// declared (adopted) files; in both cases no other unfinished leaf of the live
// plan declares it, and it has no schema trait (D12). Without a config,
// nothing is grantable.
func grantable(in Input, added map[model.TaskID][]string) bool {
	return grantRefusal(in, added) == ""
}

// grantRefusal is "" when grantable holds, else why the first refused file
// (tasks in order) is not granted. A file another unfinished leaf declares
// names that owning task (R16).
func grantRefusal(in Input, added map[model.TaskID][]string) string {
	cfg := in.Cfg
	if cfg == nil {
		return "no config"
	}
	if len(added) == 0 {
		return "no file added"
	}
	live := in.PlanFacts.Live
	var all []string
	for _, files := range added {
		all = append(all, files...)
	}
	classes := pathclass.Classify(cfg.Classes, all)
	tests := pathclass.InClasses(classes, cfg.TraitClasses(traitTests))
	schema := cfg.SchemaPaths(all)
	leaves := live.Leaves()
	for _, task := range slices.Sorted(maps.Keys(added)) {
		if !slices.Contains(leaves, task) {
			return fmt.Sprintf("task %s is not a leaf of the live plan", task)
		}
		dirs := map[string]bool{}
		if t := adoptedTask(in.Plan, task); t != nil {
			for _, f := range t.Files {
				dirs[path.Dir(f)] = true
			}
		}
		for _, f := range added[task] {
			if slices.Contains(schema, f) {
				return fmt.Sprintf("%s has the schema trait", f)
			}
			if !slices.Contains(tests, f) && !dirs[path.Dir(f)] {
				return fmt.Sprintf("%s is not a test file and not in a directory of task %s's files", f, task)
			}
			for _, other := range leaves {
				if other == task {
					continue
				}
				if it := in.Run.Items[other]; it != nil && it.Committed {
					continue
				}
				if slices.Contains(live.Tasks[other].Files, f) {
					return fmt.Sprintf("%s is declared by unfinished task %s", f, other)
				}
			}
		}
	}
	return ""
}

// adoptedTask returns task of p, or nil when p or the task is missing.
func adoptedTask(p *plan.Plan, task model.TaskID) *plan.Task {
	if p == nil {
		return nil
	}
	return p.Tasks[task]
}

// classifyAdopted classifies p against the adopted plan in.Plan. When the
// adopted text cannot be found (PlanFacts.AdoptedUnknown), in.Plan is not the
// adopted plan, so any plan whose hash differs from Run.PlanHash counts as a
// structural change (S17.8). Callers check that hash first.
func classifyAdopted(in Input, p *plan.Plan) plan.Change {
	if in.PlanFacts.AdoptedUnknown {
		return plan.Change{Kind: plan.ChangeStructural}
	}
	return plan.Classify(in.Plan, p)
}
