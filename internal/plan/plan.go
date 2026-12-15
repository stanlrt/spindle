// Package plan parses spindle plan files and validates their task tree.
package plan

import "github.com/stanlrt/spindle/internal/model"

// Task is one node of a plan's task tree.
type Task struct {
	ID              model.TaskID
	Title           string
	Depth           int
	Parent          model.TaskID
	Children        []model.TaskID
	Files           []string
	Produces        []string
	Consumes        []string
	Test            string
	IntegrationTest string
	OpenQuestions   []string
	// Risk lists the risk tags a leaf declares; empty when the key is absent.
	Risk []model.RiskTag
	// RiskDeclared reports whether the block sets the risk key, even as [].
	RiskDeclared bool
	// Section is the raw text of the task's own section: the heading and the
	// spindle-task block, up to the next task heading of any depth.
	Section string
	// SectionLines is the number of lines in Section.
	SectionLines int
	// HeadingLine is the 1-based line of the task heading.
	HeadingLine int
	// BlockLine is the 1-based line of the spindle-task block's opening fence.
	BlockLine int
}

// Plan is a parsed plan file.
type Plan struct {
	Path     string
	Preamble string
	Type     model.ChangeType
	Slug     string
	// SpecPath is the backticked repo-relative path that opens the preamble
	// line starting with **Spec:**; empty when there is none.
	SpecPath string
	// SpecLine is the 1-based line of that **Spec:** line; 0 when the
	// preamble has none.
	SpecLine int
	Tasks    map[model.TaskID]*Task
	// Order lists every task ID in document order.
	Order []model.TaskID
}

// Limits bounds the task tree. Validate reports every breach.
type Limits struct {
	MaxDepth    int
	MaxChildren int
	MaxLeaves   int
	// Vocab is nil until config supplies it: then the type is not checked.
	Vocab *Vocabulary
	// Finished marks the leaves a run has committed. It is nil outside a
	// run. The sibling-file rule does not refuse a pair of siblings in which
	// one is finished (R15). It is a pointer, as Vocab is, so Limits stays
	// comparable with ==.
	Finished *TaskSet
}

// TaskSet is a set of task IDs.
type TaskSet map[model.TaskID]bool

// finished reports that the run has committed leaf id.
func (l Limits) finished(id model.TaskID) bool {
	return l.Finished != nil && (*l.Finished)[id]
}

// Vocabulary is the config's allowed change types.
type Vocabulary struct {
	Types []string
}

// Leaves returns the leaf task IDs in document order.
func (p *Plan) Leaves() []model.TaskID {
	var out []model.TaskID
	for _, id := range p.Order {
		if len(p.Tasks[id].Children) == 0 {
			out = append(out, id)
		}
	}
	return out
}

// Problem is one validation finding. Tasks lists the task IDs its message
// names, in the order the message names them; it is empty for a finding
// about the plan as a whole.
type Problem struct {
	Tasks []model.TaskID
	Msg   string
}

// Error returns Msg.
func (p *Problem) Error() string { return p.Msg }
