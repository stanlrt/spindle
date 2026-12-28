package task

import (
	"reflect"
	"strings"
	"testing"
)

const builderReport = `
summary = "Adds the export."
interface = """
func Export(w io.Writer, r Report) error
"""
not_done = "None"

[[evidence]]
rule  = "rows match"
proof = "TestRoundTrip"

[[evidence]]
rule  = "page works"
proof = "Ran the command, 3 rows"
`

var reportRules = []string{"rows match", "page works"}

func TestParseReport(t *testing.T) {
	got, problems := ParseReport("report.toml", []byte(builderReport), reportRules)
	wantProblems(t, problems)
	want := Report{
		Summary:   "Adds the export.",
		Interface: "func Export(w io.Writer, r Report) error\n",
		NotDone:   "None",
		Evidence:  []Evidence{{"rows match", "TestRoundTrip"}, {"page works", "Ran the command, 3 rows"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseReport = %+v\nwant %+v", got, want)
	}
}

func TestParseReportRefuses(t *testing.T) {
	edit := func(old, new string) string {
		if !strings.Contains(builderReport, old) {
			t.Fatalf("the example lacks %q", old)
		}
		return strings.Replace(builderReport, old, new, 1)
	}
	page := "[[evidence]]\nrule  = \"page works\"\nproof = \"Ran the command, 3 rows\"\n"
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"missing summary", edit("summary = \"Adds the export.\"\n", ""), []string{"report.toml: summary: is missing or empty; "}},
		{"blank summary", edit("Adds the export.", "  "), []string{"summary: is missing or empty"}},
		{"missing interface", edit("interface = \"\"\"\nfunc Export(w io.Writer, r Report) error\n\"\"\"\n", ""),
			[]string{`interface: is missing or empty; write the exact names, signatures or formats that other work can use, or "None"`}},
		{"missing not_done", edit("not_done = \"None\"\n", ""), []string{"not_done: is missing or empty"}},
		{"rule without evidence", edit(page, ""), []string{`evidence: has no entry for the rule "page works"`}},
		{"evidence without proof", edit("Ran the command, 3 rows", ""), []string{"evidence[2].proof: is missing or empty"}},
		{"evidence for another rule", builderReport + "\n[[evidence]]\nrule = \"other\"\nproof = \"p\"\n",
			[]string{`evidence[3].rule: "other" is no accept rule of this task`}},
		{"evidence without rule", builderReport + "\n[[evidence]]\nproof = \"p\"\n", []string{"evidence[3].rule: "}},
		{"unknown key in an entry", builderReport + "note = 1\n", []string{"report.toml: evidence[2].note: is not a known key; remove it, or use one of rule, proof"}},
		{"unknown key", "status = \"done\"\n" + builderReport, []string{"report.toml:1: status: is not a known key"}},
		{"control character in the summary", edit("Adds the export.", `a\u0000b`), []string{"report.toml: summary: holds the character U+0000, which is not allowed here; remove it"}},
		{"control character in not_done", edit(`"None"`, `"\u001b[31mNone"`), []string{"not_done: holds the character U+001B"}},
		{"control character in a proof", edit("TestRoundTrip", `a\u0000`), []string{"evidence[1].proof: holds the character U+0000"}},
		{"control character in the interface", edit("(w io.Writer", `\u0000(w io.Writer`), []string{"interface: holds the character U+0000"}},
		{"Windows line ends", strings.ReplaceAll(builderReport, "\n", "\r\n"), nil},
		{"wrong type", edit(`not_done = "None"`, "not_done = []"), []string{"not_done: is not a string"}},
		{"syntax error", "summary = \n", []string{"report.toml:1: syntax: "}},
		{"empty file", "", []string{"summary: ", "interface: ", "not_done: ", `"rows match"`, `"page works"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseReport("report.toml", []byte(tc.src), reportRules)
			wantProblems(t, problems, tc.want...)
		})
	}
}
