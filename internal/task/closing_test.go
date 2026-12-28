package task

import (
	"strings"
	"testing"
	"time"
)

var closingExample = Closing{
	Date: time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC), ID: "export-csv", Outcome: Done,
	TaskBlob: blobA, SpecBlob: blobB, Title: "Export reports as CSV",
}

const closingLine = "2027-01-08\texport-csv\tdone\t" + blobA + "\t" + blobB + "\tExport reports as CSV\n"

func TestClosingRoundTrip(t *testing.T) {
	stub := closingExample
	stub.Outcome, stub.SpecBlob = Cancelled, NoBlob
	long := closingExample
	long.TaskBlob = strings.Repeat("a", 64)
	damaged := stub
	damaged.TaskBlob = NoBlob
	for _, c := range []Closing{closingExample, stub, long, damaged} {
		line, err := c.Line()
		if err != nil {
			t.Fatal(err)
		}
		got, err := ClosedFile{ID: "export-csv", Data: []byte(line)}.Closings()
		if err != nil || len(got) != 1 || got[0] != c {
			t.Errorf("read back %+v, %v; want %+v", got, err, c)
		}
	}
	if line, _ := closingExample.Line(); line != closingLine {
		t.Errorf("line = %q, want %q", line, closingLine)
	}
}

func TestClosingLineRefusesWhatCannotBeReadBack(t *testing.T) {
	for _, title := range []string{"a\tb", "a\nb", ""} {
		c := closingExample
		c.Title = title
		if line, err := c.Line(); err == nil {
			t.Errorf("title %q gave line %q, want an error", title, line)
		}
	}
}

func TestClosingsKeepOrder(t *testing.T) {
	again := strings.Replace(closingLine, "done", "cancelled", 1)
	got, err := ClosedFile{ID: "export-csv", Data: []byte(closingLine + strings.TrimSuffix(again, "\n"))}.Closings()
	if err != nil || len(got) != 2 || got[1].Outcome != Cancelled {
		t.Errorf("got %+v, %v; want a done line, then a cancelled one", got, err)
	}
}

func TestClosingRefuses(t *testing.T) {
	edit := func(old, new string) string { return strings.Replace(closingLine, old, new, 1) }
	for _, tc := range []struct{ name, data, want string }{
		{"empty file", "", "docs/spindle/closed/export-csv.tsv: line: is missing"},
		{"blank line", closingLine + "\n", "export-csv.tsv:2: line: has 1 columns, not 6"},
		{"missing column", edit("\t"+blobB, ""), "export-csv.tsv:1: line: has 5 columns, not 6"},
		{"bad date", edit("2027-01-08", "8 January"), `date: "8 January" is not a date like 2027-01-08`},
		{"other id", edit("export-csv", "import-csv"), `id: "import-csv" does not match the file name`},
		{"unknown outcome", edit("done", "merged"), `outcome: "merged" is neither done nor cancelled`},
		{"damaged line", edit("done", "merged"), "; spindle writes this file; restore it from the history of git"},
		{"reopened by a later version", closingLine + edit("done", "reopened"), `export-csv.tsv:2: outcome: "reopened" comes from a newer spindle; update spindle`},
		{"a condition approved by a later version", edit("export-csv\tdone", "export-csv/dialog\tapproved"), `export-csv.tsv:1: outcome: "approved" comes from a newer spindle; update spindle`},
		{"bad task blob", edit(blobA, "abc"), `task.toml blob: "abc" is not a git object id`},
		{"no task blob", edit(blobA, "-"), "task.toml blob: "},
		{"bad spec blob", edit(blobB, "ABC"), `spec.md blob: "ABC" is not a git object id`},
		{"no title", edit("Export reports as CSV", ""), "title: is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ClosedFile{ID: "export-csv", Data: []byte(tc.data)}.Closings()
			p, ok := err.(Problem)
			if !ok {
				t.Fatalf("err = %v, want a Problem", err)
			}
			wantProblems(t, []Problem{p}, tc.want)
		})
	}
}
