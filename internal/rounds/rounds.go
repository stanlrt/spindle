// Package rounds decides what follows when the finished work of a task fails:
// another try, a redesign, or a stop because the same rule keeps failing or two
// rules contradict each other. It is pure and keeps nothing.
//
// The caller has these duties:
//
//   - It adds a round for each candidate that failed a gate, a check or a
//     question or has findings, with the result of every rule that was judged
//     on it. A conflict with trunk is no round, and neither is a gate that
//     could not run or a broken main.
//   - It calls Decide after each round, and drops all rounds once Cleared says
//     so. A round that is judged after that is round 1 again.
package rounds

import (
	"cmp"
	"slices"
)

// Limits of one task. All of them include the present round.
const (
	redesignAt = 2 // failures of one rule
	blockAt    = 3 // failures of one rule
	maxRounds  = 8
)

// Kind says who judges a rule.
type Kind string

// The kinds of rules.
const (
	Gate     Kind = "gate"
	Check    Kind = "check" // of the task itself
	Question Kind = "question"
	// Finding is a rule that only the reviewer named.
	Finding Kind = "finding"
)

// Rule names a rule. A gate has its name, any other the words by which
// a person knows it. A rule with new words is another rule.
type Rule struct {
	Kind Kind   `json:"kind"`
	Name string `json:"name"`
}

// Verdict is the result of a rule in one round.
type Verdict string

// The verdicts. A rule that a round does not list was not judged.
const (
	NotJudged Verdict = ""
	Passed    Verdict = "passed"
	Failed    Verdict = "failed"
)

// Result is the verdict on one rule.
type Result struct {
	Rule    Rule    `json:"rule"`
	Verdict Verdict `json:"verdict,omitempty"`
}

// Round holds the results of one candidate, in any order. If it lists a rule
// more than once, one failure makes the rule fail.
type Round []Result

// verdict returns the result of a rule.
func (r Round) verdict(rule Rule) Verdict {
	v := NotJudged
	for _, res := range r {
		if res.Rule != rule {
			continue
		}
		if res.Verdict == Failed {
			return Failed
		}
		if res.Verdict == Passed {
			v = Passed
		}
	}
	return v
}

func (r Round) failed() bool {
	return slices.ContainsFunc(r, func(res Result) bool { return res.Verdict == Failed })
}

// Next is what follows a round.
type Next string

// What can follow a round.
const (
	Nothing         Next = ""                 // no rule failed in it
	Retry           Next = "retry"            // the builder gets the report
	Redesign        Next = "redesign"         // a fresh session, which must not patch
	BlockedByRule   Next = "blocked by rule"  // a rule failed for the third time
	BlockedByRounds Next = "blocked by count" // the task failed too often in total
	BlockedBySwing  Next = "blocked by swing" // rules contradict each other
)

// Blocks reports whether the task waits for a person.
func (n Next) Blocks() bool {
	return n == BlockedByRule || n == BlockedByRounds || n == BlockedBySwing
}

// Failures lists the rounds in which a rule failed, counted from 1. Rounds
// without any failure are not counted.
type Failures struct {
	Rule   Rule
	Rounds []int
	// Clashes is set by Swing for the rules that contradict each other. The
	// others only failed in between.
	Clashes bool
}

// Decision is what follows the last round, and the rules that led to it: for
// Retry all that failed in the last round, for Redesign and BlockedByRule those
// of them that reached the limit, for BlockedByRounds all that ever failed, and
// for BlockedBySwing the result of Swing. They stand in the order in which they
// first failed.
type Decision struct {
	Next  Next
	Rules []Failures
}

// Decide says what follows the last round. All failures since the rounds were
// cleared count, not only those in a row. A rule that failed often but not in
// the last round changes nothing.
func Decide(rounds []Round) Decision {
	if len(rounds) == 0 || !rounds[len(rounds)-1].failed() {
		return Decision{}
	}
	if swing := Swing(rounds); swing != nil {
		return Decision{BlockedBySwing, swing}
	}
	rounds = failing(rounds)
	all := failures(rounds)
	atLeast := func(n int) []Failures {
		var out []Failures
		for _, f := range all {
			if len(f.Rounds) >= n && f.Rounds[len(f.Rounds)-1] == len(rounds) {
				out = append(out, f)
			}
		}
		return out
	}
	if rules := atLeast(blockAt); rules != nil {
		return Decision{BlockedByRule, rules}
	}
	if len(rounds) >= maxRounds {
		return Decision{BlockedByRounds, all}
	}
	if rules := atLeast(redesignAt); rules != nil {
		return Decision{Redesign, rules}
	}
	return Decision{Retry, atLeast(1)}
}

// Swing returns the rules between which the task swings, or nil. In a swing, a
// rule failed; in a later round it passed and another failed; in the last round
// it failed again and the other passed. Both must have passed, or nothing shows
// that they were repaired. The result holds the rule that came back and every
// rule that failed between its first and its last failure.
func Swing(rounds []Round) []Failures {
	if len(rounds) == 0 || !rounds[len(rounds)-1].failed() {
		return nil
	}
	rounds = failing(rounds)
	all := failures(rounds)
	member, clashes := map[Rule]bool{}, map[Rule]bool{}
	for _, a := range all {
		others := partners(rounds, a)
		if len(others) == 0 {
			continue
		}
		member[a.Rule], clashes[a.Rule] = true, true
		for _, b := range others {
			clashes[b] = true
		}
		for _, b := range all {
			if slices.ContainsFunc(b.Rounds, func(n int) bool { return a.Rounds[0] < n && n < len(rounds) }) {
				member[b.Rule] = true
			}
		}
	}
	var out []Failures
	for _, f := range all {
		if member[f.Rule] {
			f.Clashes = clashes[f.Rule]
			out = append(out, f)
		}
	}
	return out
}

// partners returns the rules that clash with a in the last round: each failed
// while a passed, and passes now that a fails again.
func partners(rounds []Round, a Failures) []Rule {
	last := rounds[len(rounds)-1]
	if last.verdict(a.Rule) != Failed {
		return nil
	}
	var out []Rule
	for _, middle := range rounds[a.Rounds[0]:] {
		if middle.verdict(a.Rule) != Passed {
			continue
		}
		for _, res := range middle {
			if res.Verdict == Failed && last.verdict(res.Rule) == Passed {
				out = append(out, res.Rule)
			}
		}
	}
	return out
}

// Cleared reports whether the rounds of a task no longer count. A reply of the
// user always clears them. Otherwise only a swing can be cleared, by a change
// or withdrawal of a rule that clashes in it. So the end of a broken main alone
// clears nothing, or the limits would start again without the user.
//
// changed holds the rules as the rounds name them: a renamed or reworded rule
// stands there with its old name.
func Cleared(rounds []Round, replied bool, changed []Rule) bool {
	return replied || slices.ContainsFunc(Swing(rounds), func(f Failures) bool {
		return f.Clashes && slices.Contains(changed, f.Rule)
	})
}

// failing returns the rounds that count.
func failing(rounds []Round) []Round {
	var out []Round
	for _, r := range rounds {
		if r.failed() {
			out = append(out, r)
		}
	}
	return out
}

// failures lists each rule that failed, by its first failure, then by kind and
// name.
func failures(rounds []Round) []Failures {
	at := map[Rule][]int{}
	for i, round := range rounds {
		for _, res := range round {
			if n := at[res.Rule]; res.Verdict == Failed && !slices.Contains(n, i+1) {
				at[res.Rule] = append(n, i+1)
			}
		}
	}
	var out []Failures
	for rule, n := range at {
		out = append(out, Failures{Rule: rule, Rounds: n})
	}
	slices.SortFunc(out, func(a, b Failures) int {
		return cmp.Or(cmp.Compare(a.Rounds[0], b.Rounds[0]),
			cmp.Compare(a.Rule.Kind, b.Rule.Kind), cmp.Compare(a.Rule.Name, b.Rule.Name))
	})
	return out
}
