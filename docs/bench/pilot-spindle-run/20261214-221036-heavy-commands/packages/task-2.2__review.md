# Review package: 61a0cf66648ff44398f06e1ed5abc068019b29a5..83bb83e65724c41accdf9679553bfa8f8afe48fb
# Scoped to: :(literal)internal/plan/diff.go :(literal)internal/plan/diff_test.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/plan/diff.go      |  4 ++--
 internal/plan/diff_test.go | 20 ++++++++++++++++++++
 2 files changed, 22 insertions(+), 2 deletions(-)

## Diff
diff --git a/internal/plan/diff.go b/internal/plan/diff.go
index 57d5c0c..1f55015 100644
--- a/internal/plan/diff.go
+++ b/internal/plan/diff.go
@@ -7,22 +7,22 @@ import (
 
 	"github.com/stanlrt/spindle/internal/model"
 )
 
 // ChangeKind classifies the difference between two versions of a plan.
 type ChangeKind string
 
 const (
 	// ChangeNone: the plans mean the same.
 	ChangeNone ChangeKind = "none"
-	// ChangeBookkeeping: only produces, consumes or shared-symbols rows differ.
+	// ChangeBookkeeping: only produces, consumes, heavy or shared-symbols rows differ.
 	ChangeBookkeeping ChangeKind = "bookkeeping"
 	// ChangeFilesAdded: the only difference is new entries in tasks' files.
 	ChangeFilesAdded ChangeKind = "files-added"
 	// ChangeProse: only task body text differs, outside spindle-task blocks
 	// and heading lines. The preamble is never prose.
 	ChangeProse ChangeKind = "prose"
 	// ChangeStructural: any other difference.
 	ChangeStructural ChangeKind = "structural"
 )
 
 // Change is the result of Classify.
@@ -48,91 +48,91 @@ func UncheckBoxes(s string) string { return checkedBoxRE.ReplaceAllString(s, "${
 // Classify compares an adopted plan with a live plan. A nil plan counts as an
 // empty one. Prose with bookkeeping is bookkeeping; prose with files-added is
 // files-added.
 func Classify(old, next *Plan) Change {
 	if old == nil {
 		old = &Plan{}
 	}
 	if next == nil {
 		next = &Plan{}
 	}
 	oldProse, oldRows := splitPreamble(old.Preamble)
 	newProse, newRows := splitPreamble(next.Preamble)
 	structural := oldProse != newProse
 	bookkeeping := !slices.Equal(oldRows, newRows)
 	prose := false
 	added := map[model.TaskID][]string{}
 	differ := map[model.TaskID]bool{}
 
 	for id := range old.Tasks {
 		if next.Tasks[id] == nil {
 			structural = true
 			differ[id] = true
 		}
 	}
 	for id, nt := range next.Tasks {
 		ot := old.Tasks[id]
 		if ot == nil {
 			structural = true
 			differ[id] = true
 			continue
 		}
 		oldHeads, oldBody := taskProse(ot)
 		newHeads, newBody := taskProse(nt)
 		if oldBody != newBody {
 			prose = true
 			differ[id] = true
 		}
 		if oldHeads != newHeads || ot.Title != nt.Title || ot.Parent != nt.Parent ||
 			ot.Test != nt.Test || ot.IntegrationTest != nt.IntegrationTest ||
 			ot.RiskDeclared != nt.RiskDeclared ||
 			!sameSet(ot.OpenQuestions, nt.OpenQuestions) || !sameSet(ot.Risk, nt.Risk) {
 			structural = true
 			differ[id] = true
 		}
-		if !sameSet(ot.Produces, nt.Produces) || !sameSet(ot.Consumes, nt.Consumes) {
+		if !sameSet(ot.Produces, nt.Produces) || !sameSet(ot.Consumes, nt.Consumes) || ot.Heavy != nt.Heavy {
 			bookkeeping = true
 			differ[id] = true
 		}
 		if !sameSet(ot.Files, nt.Files) {
 			differ[id] = true
 			for _, f := range nt.Files {
 				if !slices.Contains(ot.Files, f) {
 					added[id] = append(added[id], f)
 				}
 			}
 			for _, f := range ot.Files {
 				if !slices.Contains(nt.Files, f) {
 					structural = true
 				}
 			}
 		}
 	}
 	if !structural && !slices.Equal(old.Order, next.Order) {
 		structural = true
 		for i, id := range next.Order {
 			if old.Order[i] != id {
 				differ[id] = true
 			}
 		}
 	}
 
 	switch {
 	case structural, bookkeeping && len(added) > 0:
 		tasks := make([]model.TaskID, 0, len(differ))
 		for id := range differ {
 			tasks = append(tasks, id)
 		}
 		slices.Sort(tasks)
 		return Change{Kind: ChangeStructural, Tasks: tasks}
 	case len(added) > 0:
 		return Change{Kind: ChangeFilesAdded, Added: added}
 	case bookkeeping:
 		return Change{Kind: ChangeBookkeeping}
 	case prose:
 		return Change{Kind: ChangeProse}
 	default:
 		return Change{Kind: ChangeNone}
 	}
 }
 
 // sameSet reports whether a and b hold the same values, ignoring order.
diff --git a/internal/plan/diff_test.go b/internal/plan/diff_test.go
index 3439ac2..32a3c28 100644
--- a/internal/plan/diff_test.go
+++ b/internal/plan/diff_test.go
@@ -183,10 +183,30 @@ func TestClassifySymbolTableForms(t *testing.T) {
 	}
 }
 
 // A CRLF plan's closing fence closes its block: the carriage return is not
 // part of the fence.
 func TestIsClosingIgnoresCarriageReturn(t *testing.T) {
 	if !isClosing("```\r", "```") || !isClosing("~~~ \t\r", "~~~") {
 		t.Error("a closing fence with a trailing carriage return does not close")
 	}
 }
+
+func TestClassifyHeavy(t *testing.T) {
+	base := diffParse(t, diffBase)
+	heavy := edit(t, "id = \"1.1\"", "id = \"1.1\"\nheavy = true")
+	if got := Classify(base, heavy); got.Kind != ChangeBookkeeping || got.Tasks != nil || got.Added != nil {
+		t.Fatalf("heavy only: Classify = %+v, want bookkeeping", got)
+	}
+	testChanged := edit(t, "produces = [\"A\"]\nconsumes = []\ntest = \"go test\"",
+		"produces = [\"A\"]\nconsumes = []\nheavy = true\ntest = \"go test -race\"")
+	if got := Classify(base, testChanged); got.Kind != ChangeStructural || fmt.Sprint(got.Tasks) != "[1]" {
+		t.Fatalf("heavy with test change: Classify = %+v, want structural [1]", got)
+	}
+	filesAdded := edit(t, "id = \"1\"\nfiles = [\"a.go\", \"b.go\"]", "id = \"1\"\nfiles = [\"a.go\", \"b.go\", \"x.go\"]\nheavy = true")
+	if got := Classify(base, filesAdded); got.Kind != ChangeStructural {
+		t.Fatalf("heavy with files added: Classify = %+v, want structural", got)
+	}
+	if got := Classify(base, diffParse(t, diffBase)); got.Kind != ChangeNone {
+		t.Fatalf("unchanged heavy: Classify = %+v, want none", got)
+	}
+}
