package mergepolicy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/task"
)

// Change is what the decision rests on.
type Change struct {
	// Files are all paths that the candidate adds, edits or deletes, those of
	// the closing edit included. A renamed file counts with both names. Every
	// candidate has a closing edit, so an empty list is a fault of the caller,
	// and the change waits.
	Files []string
	// GateFiles are globs for the files of the type gates, besides the settings
	// file and the paths of the type: the folder of every gate on trunk, the
	// owns of every gate on trunk, and the hook settings that the harness
	// adapters name. The folder of a gate that only the change has is left out.
	// Empty but not nil says that there are none. Nil is a fault of the caller,
	// and the change waits.
	GateFiles []string
	// Review is the current review, or the zero value without one. Only its
	// answers to the questions of Policy.Questions count, so an answer to a
	// sentence that the type no longer has is a missing one.
	Review task.Review
	// ProfileAsks is set when the profile of the task says merge = "ask".
	ProfileAsks bool
}

// Match is one type that the change has.
type Match struct {
	Type  string
	Merge Mode
	// Files are those that matched, in the order of Change.Files. If there are
	// none, the type comes from the review.
	Files []string
	// Answer is task.Yes, task.Unsure, or "" for a missing answer. It is "" too
	// when Files matched.
	Answer task.Reply
}

// Decision says whether the change waits for a person.
//
// It covers the merge policy alone. The human conditions that a task names,
// and a blocking gate without a valid proof, hold a change under every policy,
// and the caller checks them.
type Decision struct {
	Waits  bool
	Reason string  // one line for people
	Types  []Match // all types of the change, also when they decide nothing
}

// Questions returns what the reviewer must be asked: one question for each type
// that no path matched. They include types that merge by themselves, so that a
// later change of the policy needs no new review.
func (p Policy) Questions(c Change) []task.Question {
	var out []task.Question
	for _, t := range p.Types {
		if len(t.matching(c)) == 0 {
			out = append(out, t.question())
		}
	}
	return out
}

// Decide joins the paths and the answers, and applies the policy. Without the
// files it cannot tell the types, so the change waits under every policy.
func (p Policy) Decide(c Change) Decision {
	d := Decision{Waits: true, Types: p.types(c)}
	switch {
	case len(c.Files) == 0:
		d.Reason = "the files of the change are not known, which is a fault of spindle"
		return d
	case c.GateFiles == nil:
		d.Reason = "the files of the gates are not known, which is a fault of spindle"
		return d
	case c.ProfileAsks:
		d.Reason = `the profile of the task says merge = "ask"`
		return d
	}
	switch p.Merge {
	case Auto:
		d.Waits, d.Reason = false, File+` says merge = "auto"`
	case Ask:
		d.Reason = File + ` says merge = "ask"`
	case ByType:
		d.Waits, d.Reason = byType(d.Types)
	default:
		d.Reason = "there is no valid merge policy"
	}
	return d
}

func byType(types []Match) (waits bool, reason string) {
	var asking, open []string
	for _, m := range types {
		if m.Merge == Auto {
			open = append(open, m.Type)
			continue
		}
		asking = append(asking, m.Type+" ("+m.why()+")")
	}
	switch {
	case len(asking) > 0:
		return true, "a person must approve changes of type " + strings.Join(asking, ", ")
	case len(open) > 0:
		return false, "every type of the change merges by itself: " + strings.Join(open, ", ")
	}
	return false, "the change has no type that asks"
}

// types returns the types of the change. The reviewer adds types and never
// removes one: only a clear "no" keeps out a type that no path matched.
func (p Policy) types(c Change) []Match {
	var out []Match
	for _, t := range p.Types {
		m := Match{Type: t.Name, Merge: t.Merge, Files: t.matching(c)}
		if len(m.Files) == 0 {
			switch a := c.Review.Reply(t.question()); a {
			case task.No:
				continue
			case task.Yes, task.Unsure:
				m.Answer = a
			}
		}
		out = append(out, m)
	}
	return out
}

func (t Type) question() task.Question { return task.TypeQuestion(t.Name, t.Means) }

// matching returns the files of the change that a path of the type matches.
func (t Type) matching(c Change) []string {
	globs := t.Paths
	if t.Name == Gates {
		globs = slices.Concat([]string{File}, c.GateFiles, t.Paths)
	}
	var out []string
	for _, file := range c.Files {
		if slices.ContainsFunc(globs, func(g string) bool { return glob.Match(g, file) }) {
			out = append(out, file)
		}
	}
	return out
}

// why says how the type was recognised.
func (m Match) why() string {
	if n := len(m.Files); n > 0 {
		// Quoted, because the name of a file may hold control characters.
		text := fmt.Sprintf("changes %q", m.Files[0])
		if n > 1 {
			text += fmt.Sprintf(" and %d more", n-1)
		}
		return text
	}
	switch m.Answer {
	case task.Yes:
		return "the reviewer recognised it"
	case task.Unsure:
		return "the reviewer is unsure"
	case task.No: // such a type is no match
	}
	return "the reviewer has not answered"
}
