package rounds

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Text tells the user why the task is blocked and what to do. It is empty if
// the task is not blocked.
func (d Decision) Text(task string) string {
	var why string
	switch d.Next {
	case Nothing, Retry, Redesign:
		return ""
	case BlockedByRule:
		why = "The same rule failed again after a redesign:"
		if len(d.Rules) > 1 {
			why = "The same rules failed again after a redesign:"
		}
	case BlockedByRounds:
		why = fmt.Sprintf("The work failed in %d rounds:", maxRounds)
	case BlockedBySwing:
		why = "These rules seem to contradict each other, because the repair of one broke another:"
	}
	rules := d.Rules
	var others []Failures
	if d.Next == BlockedBySwing {
		rules = nil
		for _, f := range d.Rules {
			if f.Clashes {
				rules = append(rules, f)
			} else {
				others = append(others, f)
			}
		}
	}
	var b strings.Builder
	fmt.Fprintln(&b, why)
	list(&b, rules)
	if len(others) > 0 {
		b.WriteString("Also failed in between (after changing only these, reply):\n")
		list(&b, others)
	}
	ways := changes(rules)
	switch {
	case d.Next == BlockedBySwing && ways != "":
		b.WriteString("Change or withdraw one of the rules that clash, and the task goes on by itself:\n" + ways)
		b.WriteString("Or keep them all, and say which rule wins:\n")
	case d.Next == BlockedBySwing:
		b.WriteString("Say which rule wins:\n")
	case ways != "":
		b.WriteString("If a rule is wrong, change or withdraw it first:\n" + ways)
		b.WriteString("Then tell the agent how to go on:\n")
	default:
		b.WriteString("Tell the agent how to go on:\n")
	}
	fmt.Fprintf(&b, "  spindle task reply %s \"<text>\"\n", task)
	b.WriteString("A rule that fails now and then without a cause looks the same. Repair it first.")
	return b.String()
}

func list(b *strings.Builder, rules []Failures) {
	for _, f := range rules {
		fmt.Fprintf(b, "  %s: failed in %s\n", f.Rule, roundList(f.Rounds))
	}
}

// changes says how to change or withdraw the rules. It is empty if the reviewer
// alone named them, because then nothing in the repository states them.
func changes(rules []Failures) string {
	var b strings.Builder
	has := func(k Kind) bool {
		return slices.ContainsFunc(rules, func(f Failures) bool { return f.Rule.Kind == k })
	}
	for _, f := range rules {
		if f.Rule.Kind == Gate {
			fmt.Fprintf(&b, "  spindle task reply gate/%s \"<reason>\"   withdraws the gate; its rule stays a question\n", f.Rule.Name)
		}
	}
	if has(Gate) {
		b.WriteString("  to change a blocking gate, add a task of the type \"gates\" that does it\n")
	}
	if has(Check) || has(Question) {
		b.WriteString("  spindle task add <dir>   takes the folder of this task with a changed check or question\n")
	}
	if has(Question) {
		b.WriteString("  spindle gate add <dir>   takes a gate folder with a changed question\n")
	}
	return b.String()
}

// String names the rule for a person.
func (r Rule) String() string {
	if r.Kind == Gate {
		return "gate " + r.Name
	}
	return fmt.Sprintf("%s %q", r.Kind, r.Name)
}

// roundList writes "round 2" or "rounds 1, 2 and 4".
func roundList(rounds []int) string {
	words := make([]string, len(rounds))
	for i, n := range rounds {
		words[i] = strconv.Itoa(n)
	}
	last := len(words) - 1
	if last == 0 {
		return "round " + words[0]
	}
	return "rounds " + strings.Join(words[:last], ", ") + " and " + words[last]
}
