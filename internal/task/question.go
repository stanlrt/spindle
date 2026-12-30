package task

import (
	"fmt"

	"github.com/stanlrt/spindle/internal/tomlread"
)

// Question is one thing that the end reviewer must answer.
type Question struct {
	// Name identifies the question. An answer repeats it. The names of the
	// questions of one review differ.
	Name string
	Kind QuestionKind
	// Rule is the rule that the question decides, for AskRule.
	Rule string
	// Text is the whole question, with the rule or the meaning of the type. An
	// answer counts only for the text that was asked.
	Text string
}

// QuestionKind says which answers let a review pass.
type QuestionKind int

// The kinds of questions.
const (
	// AskRule asks whether a rule holds. Only "yes" passes.
	AskRule QuestionKind = iota
	// AskUnguarded asks for a stated rule that nothing checks. Only "no" passes.
	AskUnguarded
	// AskType asks whether the change is of a type. Every answer passes, because
	// the merge policy acts on it, not the review.
	AskType
)

// StandingQuestions are asked in every review of a whole change.
func StandingQuestions() []Question {
	return []Question{
		RuleQuestion("reached", "Each requested part is reached from the real entry point, and none is missing or never used",
			"Where is each requested part reached from the real entry point, and which part is missing or never used?"),
		{Name: "unguarded-rule", Kind: AskUnguarded, Text: "Does the spec, or a correction, state a rule that has no gate and no question?"},
	}
}

// RuleQuestion asks whether a rule holds.
func RuleQuestion(name, rule, text string) Question {
	return Question{Name: name, Kind: AskRule, Rule: rule, Text: text + ` Answer "yes" only if this rule holds: ` + rule}
}

// Questions are the ones that the accept entries of the task ask. The number
// in a name is the place of the entry among all accept entries.
func (t Task) Questions() []Question {
	var out []Question
	for i, a := range t.Accept {
		if a.Question != "" {
			out = append(out, RuleQuestion(fmt.Sprintf("accept/%d", i+1), a.Rule, a.Question))
		}
	}
	return out
}

// TypeQuestion asks whether the change is of a type of the merge policy. means
// is the sentence that explains the type, and may be empty.
func TypeQuestion(name, means string) Question {
	text := fmt.Sprintf("Does the change belong to the type %q, although no path of the type matched?", name)
	if !tomlread.Blank(means) {
		text += " The type means: " + means
	}
	return Question{Name: "type/" + name, Kind: AskType, Text: text}
}

// passes tells whether a review with this answer may pass. An empty reply
// means that the question has no answer.
func (q Question) passes(r Reply) bool {
	switch q.Kind {
	case AskRule:
		return r == Yes
	case AskUnguarded:
		return r == No
	case AskType:
		return true // the merge policy takes a missing answer for a "yes"
	}
	return false
}
