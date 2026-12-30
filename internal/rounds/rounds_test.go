package rounds

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var names = map[byte]Rule{
	'a': {Gate, "a"}, 'b': {Gate, "b"}, 'd': {Gate, "d"}, 'g': {Gate, "g"},
	'c': {Check, "c"}, 'e': {Check, "e"}, 'q': {Question, "q"}, 'f': {Finding, "f"},
}

// parse reads rounds such as "Ab": a capital failed, a small letter passed,
// and a rule that is missing was not judged. A space ends a round.
func parse(s string) []Round {
	var out []Round
	for word := range strings.FieldsSeq(s) {
		round := Round{}
		for _, c := range []byte(word) {
			if rule, ok := names[c|0x20]; ok {
				v := Passed
				if c&0x20 == 0 {
					v = Failed
				}
				round = append(round, Result{rule, v})
			}
		}
		out = append(out, round)
	}
	return out
}

// show writes the rules as "a13 c2 d2?": the name and the rounds of each, and a
// question mark for a rule that failed during a swing but does not clash.
func show(rules []Failures) string {
	swing := slices.ContainsFunc(rules, func(f Failures) bool { return f.Clashes })
	var out []string
	for _, f := range rules {
		s := f.Rule.Name
		for _, n := range f.Rounds {
			s += fmt.Sprint(n)
		}
		if swing && !f.Clashes {
			s += "?"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestDecide(t *testing.T) {
	for _, tc := range []struct {
		name, rounds string
		next         Next
		rules        string
	}{
		{"no rounds", "", Nothing, ""},
		{"nothing failed", "ab", Nothing, ""},
		{"nothing failed in the last round", "A A a", Nothing, ""},

		{"first failure", "Ab", Retry, "a1"},
		{"two rules fail for the first time", "BA", Retry, "a1 b1"},
		{"second failure", "A A", Redesign, "a12"},
		{"second failure of one of two", "A AB", Redesign, "a12"},
		{"third failure", "A A A", BlockedByRule, "a123"},
		{"another rule fails after two failures", "A A aB", Retry, "b3"},
		{"both keep failing", "AB AB AB", BlockedByRule, "a123 b123"},
		{"listed twice in a round", "AA", Retry, "a1"},
		{"listed as failed and passed", "Aa aA", Redesign, "a12"},

		{"a flaky rule fails alone", "A a A", Redesign, "a12"},
		{"a flaky rule fails alone for the third time", "A a A a A", BlockedByRule, "a123"},
		{"rounds without a failure do not count", "A a a a a a a a B", Retry, "b2"},

		{"swing of two gates", "Ab aB Ab", BlockedBySwing, "a13 b2"},
		{"swing of a gate and a check", "aC Ac aC", BlockedBySwing, "c13 a2"},
		{"swing after a second failure", "Ab Ab aB Ab", BlockedBySwing, "a124 b3"},
		{"swing with a round without a failure", "Ab ab aB Ab", BlockedBySwing, "a13 b2"},
		{"swing over three rules", "Abc aBc abC Abc", BlockedBySwing, "a14 b2 c3"},
		{"swing over three rules, back to the second", "Abc aBc abC aBc", BlockedBySwing, "b24 c3"},
		{"swing over three rules with a pause", "Abc aBc aBc abC Abc", BlockedBySwing, "a15 b23 c4"},
		{"another rule still fails in the last round", "ABc abC AbC", Redesign, "a13 c23"},
		{"two rules come back together", "AQb aqB AQb", BlockedBySwing, "a13 q13 b2"},
		{"a rule that failed only in the first round is not in it", "ACb acB Acb", BlockedBySwing, "a13 b2"},
		{"a new failure in the last round is not in it", "Abc aBc AbC", BlockedBySwing, "a13 b2"},
		{"swing at a third failure in the eighth round", "Q Q B B A A bC Bc", BlockedBySwing, "b348 a56? c7"},

		{"the other still fails", "Ab aB AB", Redesign, "a13 b23"},
		{"the first was not judged in between", "Ab B Ab", Redesign, "a13"},
		{"the first was not judged at first in between", "Ab B aB Ab", BlockedBySwing, "a14 b23"},
		{"the other was not judged at the end", "Ab aB A", Redesign, "a13"},
		{"a failed gate keeps the question from being asked", "A aQ A", Redesign, "a13"},
		{"a conflict with a question ends at the third failure", "A aQ A aQ A", BlockedByRule, "a135"},

		{"a rule that also failed beside the first", "AD aBD Abd", BlockedBySwing, "a13 d12 b2"},
		{"a cycle that starts with two failures", "ABc aBc abC Abc", BlockedBySwing, "a14 b12 c3"},
		{"a conflict beside a single mistake", "ADb aBD Abd", BlockedBySwing, "a13 d12 b2"},
		{"a rule that was not judged at the end does not clash", "Ab aBQ Ab", BlockedBySwing, "a13 b2 q2?"},

		{"a finding", "aF", Retry, "f1"},
		{"the same finding again", "F aF", Redesign, "f12"},
		{"the same finding for the third time", "F F F", BlockedByRule, "f123"},
		{"swing with a finding", "aF Af aF", BlockedBySwing, "f13 a2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(parse(tc.rounds))
			if got.Next != tc.next || show(got.Rules) != tc.rules {
				t.Errorf("Decide(%s) = %q %s, want %q %s", tc.rounds, got.Next, show(got.Rules), tc.next, tc.rules)
			}
		})
	}
}

// Eight different findings, each failing once, block by the total alone.
func TestEightRounds(t *testing.T) {
	var rounds []Round
	for n := 1; n <= maxRounds; n++ {
		rounds = append(rounds, Round{{Rule{Finding, fmt.Sprint("f", n)}, Failed}})
		want, rules := Retry, 1
		if n == maxRounds {
			want, rules = BlockedByRounds, maxRounds
		}
		if got := Decide(rounds); got.Next != want || len(got.Rules) != rules {
			t.Errorf("round %d: %q with %d rules, want %q with %d", n, got.Next, len(got.Rules), want, rules)
		}
	}
}

func TestCleared(t *testing.T) {
	a, b, c, d := names['a'], names['b'], names['c'], names['d']
	for _, tc := range []struct {
		name, rounds string
		replied      bool
		changed      []Rule
		want         bool
	}{
		{"nothing happened", "Ab aB Ab", false, nil, false},
		{"reply", "A A A", true, nil, true},
		{"the first rule of a swing", "Ab aB Ab", false, []Rule{a}, true},
		{"the other rule of a swing", "Ab aB Ab", false, []Rule{c, b}, true},
		{"the third rule of a cycle", "Abc aBc abC Abc", false, []Rule{c}, true},
		{"a rule that never failed", "Abc aBc Abc", false, []Rule{c}, false},
		{"a rule that failed before the swing", "D Ab aB Ab", false, []Rule{d}, false},
		{"a rule that failed in between and was not judged at the end", "Ab aBD Ab", false, []Rule{d}, false},
		{"a rule that clashes beside it", "Ab aBD Ab", false, []Rule{b}, true},
		{"a rule that failed beside the first and clashes", "ADb aBD Abd", false, []Rule{d}, true},
		{"a rule of a cycle that starts with two failures", "ABc aBc abC Abc", false, []Rule{b}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Cleared(parse(tc.rounds), tc.replied, tc.changed); got != tc.want {
				t.Errorf("Cleared = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestText(t *testing.T) {
	const hint = "A rule that fails now and then without a cause looks the same. Repair it first."
	for _, tc := range []struct{ name, rounds, want string }{
		{"retry", "A", ""},
		{"redesign", "A A", ""},
		{"swing", "Acq aDCq acQ Acq", `These rules seem to contradict each other, because the repair of one broke another:
  gate a: failed in rounds 1 and 4
  check "c": failed in round 2
  question "q": failed in round 3
Also failed in between (after changing only these, reply):
  gate d: failed in round 2
Change or withdraw one of the rules that clash, and the task goes on by itself:
  spindle task reply gate/a "<reason>"   withdraws the gate; its rule stays a question
  to change a blocking gate, add a task of the type "gates" that does it
  spindle task add <dir>   takes the folder of this task with a changed check or question
  spindle gate add <dir>   takes a gate folder with a changed question
Or keep them all, and say which rule wins:
  spindle task reply t1 "<text>"
` + hint},
		{"third failure", "A A A", `The same rule failed again after a redesign:
  gate a: failed in rounds 1, 2 and 3
If a rule is wrong, change or withdraw it first:
  spindle task reply gate/a "<reason>"   withdraws the gate; its rule stays a question
  to change a blocking gate, add a task of the type "gates" that does it
Then tell the agent how to go on:
  spindle task reply t1 "<text>"
` + hint},
		{"third failure of a finding", "F F F", `The same rule failed again after a redesign:
  finding "f": failed in rounds 1, 2 and 3
Tell the agent how to go on:
  spindle task reply t1 "<text>"
` + hint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decide(parse(tc.rounds)).Text("t1"); got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
	total := Decide(parse("A B D G C E Q F")).Text("t1")
	if !strings.HasPrefix(total, "The work failed in 8 rounds:\n  gate a: failed in round 1\n  gate b: failed in round 2\n") {
		t.Errorf("text for too many rounds:\n%s", total)
	}
}

// judged is a round as the model below reads it.
type judged = map[Rule]Verdict

// model states the rules of Decide once more, rule by rule and with no code
// shared. The map holds the members of the decision, and whether each clashes.
func model(rounds []judged) (Next, map[Rule]bool) {
	fails := func(r judged) bool {
		for _, v := range r {
			if v == Failed {
				return true
			}
		}
		return false
	}
	if !fails(rounds[len(rounds)-1]) {
		return Nothing, nil
	}
	rounds = slices.DeleteFunc(slices.Clone(rounds), func(r judged) bool { return !fails(r) })
	last := len(rounds) - 1

	swing := map[Rule]bool{}
	clash := func(a, b Rule) bool {
		for first := range last {
			for middle := first + 1; middle < last; middle++ {
				if rounds[first][a] == Failed &&
					rounds[middle][a] == Passed && rounds[middle][b] == Failed &&
					rounds[last][a] == Failed && rounds[last][b] == Passed {
					return true
				}
			}
		}
		return false
	}
	for _, a := range names {
		var others []Rule
		for _, b := range names {
			if clash(a, b) {
				others = append(others, b)
			}
		}
		if len(others) == 0 {
			continue
		}
		since := false
		for _, r := range rounds[:last] {
			for _, b := range names {
				if _, ok := swing[b]; since && r[b] == Failed && !ok {
					swing[b] = false
				}
			}
			since = since || r[a] == Failed
		}
		for _, b := range append(others, a) {
			swing[b] = true
		}
	}
	if len(swing) > 0 {
		return BlockedBySwing, swing
	}

	count, most := map[Rule]int{}, 0
	for _, r := range rounds {
		for rule, v := range r {
			if v == Failed {
				count[rule]++
			}
		}
	}
	for rule, n := range count {
		if rounds[last][rule] == Failed {
			most = max(most, n)
		}
	}
	next, least, now := Retry, 1, true
	switch {
	case most >= 3:
		next, least = BlockedByRule, 3
	case len(rounds) >= 8:
		next, now = BlockedByRounds, false
	case most == 2:
		next, least = Redesign, 2
	}
	members := map[Rule]bool{}
	for rule, n := range count {
		if n >= least && (!now || rounds[last][rule] == Failed) {
			members[rule] = false
		}
	}
	return next, members
}

func TestRandomRounds(t *testing.T) {
	letters := []byte("abdgceqf")
	seen := map[Next]int{}
	for seed := range uint64(20000) {
		rnd := rand.New(rand.NewPCG(seed, 0))
		// Few failures reach the limit of all rounds, many the other limits.
		odds := 4 + rnd.IntN(8)
		var rounds, shuffled []Round
		var plain []judged
		for range 1 + rnd.IntN(maxRounds) {
			round, m := Round{}, judged{}
			for _, letter := range letters {
				v := NotJudged
				if n := rnd.IntN(odds); n == 0 {
					v = Failed
				} else if n%2 == 0 {
					v = Passed
				}
				round, m[names[letter]] = append(round, Result{names[letter], v}), v
			}
			mixed := slices.Clone(round)
			rnd.Shuffle(len(mixed), func(i, j int) { mixed[i], mixed[j] = mixed[j], mixed[i] })
			rounds, shuffled, plain = append(rounds, round), append(shuffled, mixed), append(plain, m)
		}

		got := Decide(rounds)
		seen[got.Next]++
		next, members := model(plain)
		if got.Next != next || len(got.Rules) != len(members) {
			t.Fatalf("seed %d: Decide = %q %s, want %q %v\n%v", seed, got.Next, show(got.Rules), next, members, rounds)
		}
		for _, f := range got.Rules {
			if clashes, ok := members[f.Rule]; !ok || clashes != f.Clashes {
				t.Fatalf("seed %d: Decide = %q %s, want the rules %v\n%v", seed, got.Next, show(got.Rules), members, rounds)
			}
		}
		if (Swing(rounds) != nil) != (next == BlockedBySwing) {
			t.Fatalf("seed %d: %q, but Swing = %s", seed, next, show(Swing(rounds)))
		}
		for _, rule := range names {
			if Cleared(rounds, false, []Rule{rule}) != (next == BlockedBySwing && members[rule]) {
				t.Fatalf("seed %d: Cleared is wrong for %s in %q %s", seed, rule, got.Next, show(got.Rules))
			}
		}
		if got.Next.Blocks() != (got.Text("t") != "") {
			t.Fatalf("seed %d: %q has the text %q", seed, got.Next, got.Text("t"))
		}
		other := Decide(shuffled)
		if !reflect.DeepEqual(got, other) || got.Text("t") != other.Text("t") {
			t.Fatalf("seed %d: the order of the rules changes the result:\n%v\n%v", seed, got, other)
		}
	}
	for _, n := range []Next{Nothing, Retry, Redesign, BlockedByRule, BlockedByRounds, BlockedBySwing} {
		if seen[n] == 0 {
			t.Errorf("no random rounds led to %q", n)
		}
	}
}

// A record will hold the rounds, so they must survive its format.
func TestRoundsKeepTheirForm(t *testing.T) {
	rounds := parse("Ab aBq C")
	data, err := json.Marshal(rounds)
	if err != nil {
		t.Fatal(err)
	}
	var back []Round
	if err := json.Unmarshal(data, &back); err != nil || !reflect.DeepEqual(rounds, back) {
		t.Errorf("%s became %v, %v", data, back, err)
	}
}
