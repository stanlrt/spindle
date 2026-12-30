package gate

import (
	"strings"
	"testing"
)

func TestComparisons(t *testing.T) {
	overlaps := []Overlap{{Gate: Gate{Name: "a", Rule: "Rule of a"}, On: "x"}, {Gate: Gate{Name: "b", Rule: "Rule of b"}, On: "y"}}
	entry := func(with, verdict, reason string) string {
		return "[[compared]]\nwith = \"" + with + "\"\nrule = \"Rule of " + with + "\"\nverdict = \"" + verdict + "\"\nreason = \"" + reason + "\"\n"
	}
	both := entry("a", "compatible", "Because.") + entry("b", "unsure", "Perhaps.")
	for _, tc := range []struct {
		name, toml string
		want       []string
	}{
		{"a verdict for each", both, nil},
		{"one more", both + entry("gone", "conflict", "It was."), nil},
		{"one is missing", entry("a", "conflict", "No."), []string{`docs/spindle/gates/x/compared.toml: compared: has no verdict on "b", which overlaps on y and says: Rule of b; compare the two rules and add a [[compared]] entry with = "b"`}},
		{"empty file", "", []string{`no verdict on "a"`, `no verdict on "b"`}},
		{"verdict in other words", entry("a", "fine", "Yes.") + entry("b", "", "Yes."), []string{`compared[1].verdict: is "fine"; write one of ["compatible" "conflict" "unsure"]`, `compared[2].verdict: is ""`}},
		{"no reason", entry("a", "conflict", " ") + entry("b", "conflict", "No."), []string{"compared[1].reason: is missing"}},
		{"no rule", strings.Replace(both, "rule = \"Rule of a\"\n", "", 1), []string{"compared[1].rule: is missing or empty; copy the rule of the other gate"}},
		{"older rule", strings.Replace(both, "Rule of b", "Rule of b in other words", 1), []string{`compared: has a verdict on an older rule of "b", which now says: Rule of b; compare the two rules again`}},
		{"no name", both + entry("", "conflict", "No."), []string{"compared[3].with: is missing"}},
		{"twice", both + entry("a", "conflict", "No."), []string{`compared[3].with: names "a" a second time`}},
		{"unknown keys", both + "note = \"r\"\n[more]\n", []string{"more: is not a known key", "compared[2].note: is not a known key"}},
		{"wrong type", "compared = 1", []string{"compared: is not a list of tables"}},
		{"syntax", "[[compared", []string{"compared.toml:1: syntax: "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := Comparisons(folder("x", shortTOML, map[string]string{"compared.toml": tc.toml}), overlaps)
			wantProblems(t, problems, tc.want...)
		})
	}
	_, problems := Comparisons(folder("x", shortTOML, nil), overlaps[:1])
	wantProblems(t, problems, `no verdict on "a"`)
	_, problems = Comparisons(folder("x", shortTOML, nil), nil)
	wantProblems(t, problems)

	got, _ := Comparisons(folder("x", shortTOML, map[string]string{"compared.toml": both}), overlaps)
	if len(got) != 2 || got[1] != (Compared{With: "b", Rule: "Rule of b", Verdict: Unsure, Reason: "Perhaps."}) {
		t.Errorf("Comparisons = %+v", got)
	}
}
