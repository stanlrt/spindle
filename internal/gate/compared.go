package gate

import (
	"fmt"
	"strings"

	"github.com/stanlrt/spindle/internal/tomlread"
)

// Verdict says whether two rules can hold together.
type Verdict string

// The verdicts.
const (
	Compatible Verdict = "compatible"
	Conflict   Verdict = "conflict"
	Unsure     Verdict = "unsure"
)

// Compared is what an agent found when it compared the rule of a gate with
// another one.
type Compared struct {
	With string // the name of the other gate
	// Rule repeats the rule of the other gate. The verdict is about this text,
	// so it does not hold for a new one.
	Rule    string
	Verdict Verdict
	Reason  string
}

// Comparisons reads compared.toml in the folder of a gate and checks that it
// has a verdict for each overlap, on the rule as it is now. A verdict on another
// gate stays allowed, because gates come and go while the file stays.
func Comparisons(f Folder, overlaps []Overlap) ([]Compared, []Problem) {
	c := &tomlread.File{Name: f.path("compared.toml")}
	var out []Compared
	// A missing file reads like an empty one: every verdict is missing.
	data, _ := f.file("compared.toml")
	top, ok := c.Open(data)
	if !ok {
		return nil, c.Problems
	}
	top.Only([]string{"compared"})
	entries := top.Entries("compared")
	for _, e := range entries {
		e.Only([]string{"with", "rule", "verdict", "reason"})
		out = append(out, Compared{With: e.Text("with"), Rule: e.Text("rule"), Verdict: Verdict(e.Text("verdict")), Reason: e.Line("reason")})
	}
	if c.Mistyped {
		return out, c.Problems
	}
	judged := map[string]Compared{}
	for i, v := range out {
		e := entries[i]
		e.Need(e.Key("with"), v.With, "name the other gate")
		e.Need(e.Key("rule"), v.Rule, "copy the rule of the other gate")
		e.Need(e.Key("reason"), v.Reason, "say in one sentence why")
		switch v.Verdict {
		case Compatible, Conflict, Unsure:
		default:
			e.Refuse(e.Key("verdict"), fmt.Sprintf("is %q", v.Verdict), fmt.Sprintf("write one of %q", []Verdict{Compatible, Conflict, Unsure}))
		}
		if _, ok := judged[v.With]; ok {
			e.Refuse(e.Key("with"), fmt.Sprintf("names %q a second time", v.With), "keep one verdict for each gate")
		}
		judged[v.With] = v
	}
	for _, o := range overlaps {
		v, ok := judged[o.Gate.Name]
		switch rule := strings.TrimSpace(o.Gate.Rule); {
		case !ok:
			c.Refuse("compared", fmt.Sprintf("has no verdict on %q, which overlaps on %s and says: %s", o.Gate.Name, o.On, o.Gate.Rule),
				fmt.Sprintf("compare the two rules and add a [[compared]] entry with = %q", o.Gate.Name))
		case !tomlread.Blank(v.Rule) && strings.TrimSpace(v.Rule) != rule:
			c.Refuse("compared", fmt.Sprintf("has a verdict on an older rule of %q, which now says: %s", o.Gate.Name, rule),
				"compare the two rules again, then write the new verdict and copy the new rule")
		}
	}
	return out, c.Problems
}
