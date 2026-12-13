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
	Tasks    map[model.TaskID]*Task
	// Order lists every task ID in document order.
	Order []model.TaskID
}

// Limits bounds the task tree. Validate reports every breach.
type Limits struct {
	MaxDepth    int
	MaxChildren int
	MaxLeaves   int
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
