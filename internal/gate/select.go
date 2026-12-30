package gate

import (
	"slices"

	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// covers reports whether the file is an input of the gate. The files of tasks
// never are: to add or close a task changes no result.
func (g Gate) covers(file string) bool {
	return !trunk.TaskFile(file) && matchAny(g.Inputs, file)
}

// dependsOn reports whether a result of the gate depends on the file.
func (g Gate) dependsOn(file string) bool { return g.covers(file) || matchAny(g.Owns, file) }

func matchAny(globs []string, file string) bool {
	return slices.ContainsFunc(globs, func(glob string) bool { return task.Matches(glob, file) })
}

// Select returns the command gates that a change needs. changed lists the paths
// that it adds, changes or deletes, for a renamed file both. The gates that run
// only at landing are left out unless landing is set. Question-only gates are
// returned by SelectQuestions instead.
func Select(gates []Gate, changed []string, landing bool) []Gate {
	var out []Gate
	for _, g := range gates {
		if g.Question != "" {
			continue
		}
		if (landing || g.When != AtLanding) && slices.ContainsFunc(changed, g.covers) {
			out = append(out, g)
		}
	}
	return out
}

// SelectQuestions returns the end-reviewer questions for question gates whose
// inputs match changed and that are active (Blocks == Yes).
func SelectQuestions(gates []Gate, changed []string) []task.Question {
	var out []task.Question
	for _, g := range gates {
		if g.Question == "" || g.Blocks != Yes {
			continue
		}
		if slices.ContainsFunc(changed, g.covers) {
			out = append(out, task.RuleQuestion("gate/"+g.Name, g.Rule, g.Question))
		}
	}
	return out
}

// Overlap is another gate whose inputs may hold a file of this one.
type Overlap struct {
	Gate Gate
	// On names the two globs.
	On string
}

// Overlaps returns the gates whose rule may contradict the rule of g, because
// both may be about one file. The file need not exist yet, so this follows the
// same rule as the collision of two tasks.
func Overlaps(g Gate, others []Gate) []Overlap {
	var out []Overlap
	for _, o := range others {
		if o.Name == g.Name {
			continue
		}
		if on := task.Overlap(g.Inputs, o.Inputs); on != "" {
			out = append(out, Overlap{Gate: o, On: on})
		}
	}
	return out
}
