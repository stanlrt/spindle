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
	approved := Closing{
		Date: time.Date(2027, 1, 9, 0, 0, 0, 0, time.UTC), ID: "export-csv/dialog", Outcome: Approved,
		TaskBlob: blobA, SpecBlob: blobB, Title: "Export reports as CSV",
	}
	reopenedCond := Closing{
		Date: time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC), ID: "export-csv/dialog", Outcome: Reopened,
		TaskBlob: blobA, SpecBlob: blobB, Title: "dialog needs contrast fix",
	}
	reopenedTask := Closing{
		Date: time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC), ID: "export-csv", Outcome: Reopened,
		TaskBlob: blobA, SpecBlob: blobB, Title: "dialog needs contrast fix",
	}
	for _, c := range []Closing{closingExample, stub, long, damaged, approved, reopenedCond, reopenedTask} {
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
		{"unknown outcome", edit("done", "merged"), `outcome: "merged" is not one of done, cancelled, approved or reopened; update spindle`},
		{"damaged line", edit("2027-01-08", "8 January"), "; spindle writes this file; restore it from the history of git"},
		{"approved without condition", edit("done", "approved"), `id: "export-csv" must name a condition as <task>/<name> for approved`},
		{"done with condition", edit("export-csv\tdone", "export-csv/dialog\tdone"), `id: "export-csv/dialog" cannot name a condition for done`},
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

func TestReadClosedMergesPackedAndUnpackedPrecedence(t *testing.T) {
	packedDone := "2027-01-01\texport-csv\tdone\t" + blobA + "\t" + blobB + "\tExport reports as CSV\n"
	packedOldOnly := "2027-01-02\tlegacy-task\tdone\t" + blobA + "\t" + NoBlob + "\tLegacy task\n"
	newerCancelled := "2027-01-10\texport-csv\tcancelled\t" + blobA + "\t" + blobB + "\tExport reports as CSV\n"
	unpackedOnly := "2027-01-11\tfresh-task\tdone\t" + blobA + "\t" + blobB + "\tFresh task\n"

	merged, probs := ReadClosed(
		[]byte(packedDone+packedOldOnly),
		[]ClosedFile{
			{ID: "export-csv", Data: []byte(newerCancelled)},
			{ID: "fresh-task", Data: []byte(unpackedOnly)},
		},
	)
	if len(probs) != 0 {
		t.Fatalf("unexpected problems: %v", probs)
	}
	if len(merged) != 3 {
		t.Fatalf("len(merged) = %d, want 3", len(merged))
	}
	byID := map[string]ClosedFile{}
	for _, f := range merged {
		byID[f.ID] = f
	}

	// Same ID in both closed.tsv and closed/<id>.tsv: closed/ line MUST appear after packed line and win.
	lines, err := byID["export-csv"].Closings()
	if err != nil {
		t.Fatalf("export-csv Closings: %v", err)
	}
	if len(lines) != 2 || lines[0].Outcome != Done || lines[1].Outcome != Cancelled {
		t.Fatalf("export-csv lines = %+v, want [done, cancelled] (closed/ newer than closed.tsv)", lines)
	}
	if lines, err := byID["legacy-task"].Closings(); err != nil || len(lines) != 1 || lines[0].Outcome != Done {
		t.Fatalf("legacy-task lines = %+v, %v", lines, err)
	}
	if lines, err := byID["fresh-task"].Closings(); err != nil || len(lines) != 1 || lines[0].Outcome != Done {
		t.Fatalf("fresh-task lines = %+v, %v", lines, err)
	}

	// Damaged packed line reports Problem against docs/spindle/closed.tsv.
	_, badProbs := ReadClosed([]byte("bad-line\n"), nil)
	if len(badProbs) != 1 || badProbs[0].File != PackedClosedPath {
		t.Fatalf("badProbs = %+v, want 1 problem on %s", badProbs, PackedClosedPath)
	}

	// Empty closed/<id>.tsv must not be hidden behind an older packed line.
	emptyMerged, _ := ReadClosed([]byte(packedDone), []ClosedFile{{ID: "export-csv", Data: nil}})
	if _, err := emptyMerged[0].Closings(); err == nil {
		t.Fatal("empty closed/export-csv.tsv was masked by packed closed.tsv")
	}
}

func TestPackClosedDeterministicAndAppendsAfterExisting(t *testing.T) {
	existing := "2027-01-01\talpha\tdone\t" + blobA + "\t" + blobB + "\tAlpha\n"
	files := []ClosedFile{
		{ID: "charlie", Data: []byte("2027-01-03\tcharlie\tdone\t" + blobA + "\t" + NoBlob + "\tCharlie")}, // no trailing newline
		{ID: "alpha", Data: []byte("2027-01-05\talpha\tcancelled\t" + blobA + "\t" + blobB + "\tAlpha\n")},
		{ID: "bravo", Data: []byte("2027-01-02\tbravo\tdone\t" + blobA + "\t" + blobB + "\tBravo\n")},
	}
	packed, packedFiles, err := PackClosed([]byte(existing), files)
	if err != nil {
		t.Fatalf("PackClosed: %v", err)
	}
	if len(packedFiles) != 3 || packedFiles[0].ID != "alpha" || packedFiles[1].ID != "bravo" || packedFiles[2].ID != "charlie" {
		t.Fatalf("packedFiles order = %+v, want [alpha bravo charlie]", packedFiles)
	}
	merged, probs := ReadClosed(packed, nil)
	if len(probs) != 0 {
		t.Fatalf("ReadClosed after PackClosed problems: %v", probs)
	}
	byID := map[string]ClosedFile{}
	for _, f := range merged {
		byID[f.ID] = f
	}
	// alpha's newer packed line must follow its older packed line.
	alphaLines, err := byID["alpha"].Closings()
	if err != nil || len(alphaLines) != 2 || alphaLines[0].Outcome != Done || alphaLines[1].Outcome != Cancelled {
		t.Fatalf("alpha lines after PackClosed = %+v, %v; want [done, cancelled]", alphaLines, err)
	}
	// Invalid file is refused.
	if _, _, err := PackClosed(nil, []ClosedFile{{ID: "bad", Data: []byte("not-a-closing-line\n")}}); err == nil {
		t.Fatal("PackClosed accepted invalid closing file")
	}
	// Corrupt existing closed.tsv is refused (I3).
	if _, _, err := PackClosed([]byte("corrupt-line\n"), files[:1]); err == nil {
		t.Fatal("PackClosed appended onto corrupt existing closed.tsv")
	}
}

func TestReadClosedErrorAttributionWithPerTaskFile(t *testing.T) {
	// M8: A damaged line in closed.tsv for an ID that also has a valid
	// closed/<id>.tsv must be attributed to docs/spindle/closed.tsv (in
	// problems), NOT injected into closed/<id>.tsv.
	badPacked := "bad-date\texport-csv\tdone\t" + blobA + "\t" + blobB + "\tExport\n"
	goodPerTask := "2027-01-10\texport-csv\tdone\t" + blobA + "\t" + blobB + "\tExport\n"
	merged, probs := ReadClosed([]byte(badPacked), []ClosedFile{{ID: "export-csv", Data: []byte(goodPerTask)}})
	if len(probs) != 1 || probs[0].File != PackedClosedPath || probs[0].Line != 1 {
		t.Fatalf("probs = %+v, want 1 problem at %s:1", probs, PackedClosedPath)
	}
	if len(merged) != 1 {
		t.Fatalf("len(merged) = %d, want 1", len(merged))
	}
	if lines, err := merged[0].Closings(); err != nil || len(lines) != 1 {
		t.Fatalf("per-task ClosedFile misattributed closed.tsv error: lines=%+v err=%v", lines, err)
	}
}
