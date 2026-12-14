# Review package: 8052235050aeb27a8be695a44a72ee55c43fdf94..29920e6a9e27298041ca66480231d67db5d70d3e
# Scoped to: :(literal)internal/plan/plan.go :(literal)internal/plan/parse.go :(literal)internal/plan/heavy_test.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/plan/heavy_test.go | 97 +++++++++++++++++++++++++++++++++++++++++++++
 internal/plan/parse.go      |  2 +
 internal/plan/plan.go       |  4 +-
 3 files changed, 102 insertions(+), 1 deletion(-)

## Diff
diff --git a/internal/plan/heavy_test.go b/internal/plan/heavy_test.go
new file mode 100644
index 0000000..158c2ab
--- /dev/null
+++ b/internal/plan/heavy_test.go
@@ -0,0 +1,97 @@
+package plan
+
+import (
+	"fmt"
+	"strings"
+	"testing"
+)
+
+// heavyPreamble is a valid spindle-run block. Fences use ~~~ so the test
+// text needs no backticks.
+const heavyPreamble = "~~~spindle-run\ntype = \"feature\"\nslug = \"heavy-commands\"\n~~~\n\n"
+
+// heavyBlock is a spindle-task block for task id with extra TOML lines.
+func heavyBlock(id, extra string) string {
+	return "~~~spindle-task\nid = \"" + id + "\"\n" + extra + "~~~\n"
+}
+
+func parseHeavy(t *testing.T, sections string) (*Plan, error) {
+	t.Helper()
+	return Parse("plan.md", []byte(heavyPreamble+sections))
+}
+
+func TestHeavyLeafTrue(t *testing.T) {
+	p, err := parseHeavy(t, "## Task 1: Build\n\n"+
+		heavyBlock("1", "test = \"go test ./...\"\nheavy = true\n"))
+	if err != nil {
+		t.Fatalf("Parse: %v", err)
+	}
+	if !p.Tasks["1"].Heavy {
+		t.Fatal("leaf with heavy = true: Task.Heavy is false")
+	}
+}
+
+func TestHeavyParentTrue(t *testing.T) {
+	p, err := parseHeavy(t, "## Task 1: Group\n\n"+
+		heavyBlock("1", "integration_test = \"go test ./...\"\nheavy = true\n")+
+		"\n### Task 1.1: Leaf\n\n"+
+		heavyBlock("1.1", "test = \"go test ./x/\"\n"))
+	if err != nil {
+		t.Fatalf("Parse: %v", err)
+	}
+	if !p.Tasks["1"].Heavy {
+		t.Fatal("parent with heavy = true: Task.Heavy is false")
+	}
+	if p.Tasks["1.1"].Heavy {
+		t.Fatal("child without heavy key: Task.Heavy is true")
+	}
+}
+
+func TestHeavyAbsentIsFalse(t *testing.T) {
+	p, err := parseHeavy(t, "## Task 1: Build\n\n"+
+		heavyBlock("1", "test = \"go test ./...\"\n"))
+	if err != nil {
+		t.Fatalf("Parse: %v", err)
+	}
+	if p.Tasks["1"].Heavy {
+		t.Fatal("absent heavy key: Task.Heavy is true")
+	}
+}
+
+func TestHeavyExplicitFalse(t *testing.T) {
+	p, err := parseHeavy(t, "## Task 1: Build\n\n"+
+		heavyBlock("1", "test = \"go test ./...\"\nheavy = false\n"))
+	if err != nil {
+		t.Fatalf("Parse: %v", err)
+	}
+	if p.Tasks["1"].Heavy {
+		t.Fatal("heavy = false: Task.Heavy is true")
+	}
+}
+
+func TestHeavyNotBooleanIsError(t *testing.T) {
+	sections := "## Task 1: Build\n\n" +
+		heavyBlock("1", "test = \"go test ./...\"\nheavy = \"yes\"\n")
+	_, err := parseHeavy(t, sections)
+	if err == nil {
+		t.Fatal("heavy = \"yes\": want a parse error, got none")
+	}
+
+	// The error must name the plan line of the heavy key.
+	want := 0
+	for i, line := range strings.Split(heavyPreamble+sections, "\n") {
+		if strings.TrimSpace(line) == `heavy = "yes"` {
+			want = i + 1
+		}
+	}
+	if want == 0 {
+		t.Fatal("test setup: heavy line not found")
+	}
+	prefix := fmt.Sprintf("plan.md:%d:", want)
+	if !strings.HasPrefix(err.Error(), prefix) {
+		t.Fatalf("error %q does not name the heavy line; want prefix %q", err, prefix)
+	}
+	if !strings.Contains(err.Error(), "heavy") {
+		t.Fatalf("error %q does not name the heavy key", err)
+	}
+}
diff --git a/internal/plan/parse.go b/internal/plan/parse.go
index 0a7d536..a22c8ef 100644
--- a/internal/plan/parse.go
+++ b/internal/plan/parse.go
@@ -43,20 +43,21 @@ type rawRun struct {
 	Slug string `toml:"slug"`
 }
 
 type rawTask struct {
 	ID              string    `toml:"id"`
 	Files           []string  `toml:"files"`
 	Produces        []string  `toml:"produces"`
 	Consumes        []string  `toml:"consumes"`
 	Test            string    `toml:"test"`
 	IntegrationTest string    `toml:"integration_test"`
+	Heavy           bool      `toml:"heavy"`
 	OpenQuestions   []string  `toml:"open_questions"`
 	Risk            *[]string `toml:"risk"`
 }
 
 // Parse parses a plan. name is used in error messages as name:line.
 func Parse(name string, src []byte) (*Plan, error) {
 	lines := strings.Split(string(src), "\n")
 	if n := len(lines); n > 0 && lines[n-1] == "" {
 		lines = lines[:n-1] // the final newline ends the last line; it is not an empty line
 	}
@@ -142,105 +143,106 @@ func headingEnd(headings []heading, hi, n int) int {
 func addTask(p *Plan, name string, lines []string, h heading, end int, fences []fence) error {
 	line := h.idx + 1
 	parts := strings.Split(h.number, ".")
 	depth := len(parts)
 	id := model.TaskID(h.number)
 
 	if depth > maxDepth {
 		return errAt(name, line, fmt.Sprintf("task %s: depth %d exceeds %d", id, depth, maxDepth))
 	}
 	if _, dup := p.Tasks[id]; dup {
 		return errAt(name, line, fmt.Sprintf("duplicate task id %s", id))
 	}
 	var parent model.TaskID
 	if depth > 1 {
 		parent = model.TaskID(strings.Join(parts[:depth-1], "."))
 		if _, ok := p.Tasks[parent]; !ok {
 			return errAt(name, line, fmt.Sprintf("task %s: parent %s is not declared above", id, parent))
 		}
 	}
 
 	var blocks []fence
 	for _, f := range fences {
 		if f.start >= h.idx && f.start < end && f.info == taskInfo {
 			blocks = append(blocks, f)
 		}
 	}
 	switch {
 	case len(blocks) == 0:
 		return errAt(name, line, fmt.Sprintf("task %s: no spindle-task block", id))
 	case len(blocks) > 1:
 		return errAt(name, blocks[1].start+1, fmt.Sprintf("task %s: more than one spindle-task block", id))
 	}
 
 	var raw rawTask
 	if err := decodeBlock(name, lines, blocks[0], &raw); err != nil {
 		return err
 	}
 	bl := blocks[0].start + 1
 	switch {
 	case raw.ID == "":
 		return errAt(name, bl, fmt.Sprintf("task %s: missing id", id))
 	case raw.ID != h.number:
 		return errAt(name, bl, fmt.Sprintf("task %s: block id %q differs from heading number", id, raw.ID))
 	}
 	fields := []struct {
 		name string
 		list []string
 	}{{"files", raw.Files}, {"produces", raw.Produces}, {"consumes", raw.Consumes}}
 	for _, f := range fields {
 		for _, v := range f.list {
 			if strings.TrimSpace(v) == "" {
 				return errAt(name, bl, fmt.Sprintf("task %s: empty string in %s", id, f.name))
 			}
 		}
 	}
 
 	var rawRisk []string
 	if raw.Risk != nil {
 		rawRisk = *raw.Risk
 	}
 	risk, err := parseRisk(name, lines, blocks[0], rawRisk)
 	if err != nil {
 		return err
 	}
 
 	var files []string
 	for _, f := range raw.Files {
 		c, bad := cleanFile(f)
 		if bad != "" {
 			return errAt(name, bl, fmt.Sprintf("task %s: %s", id, bad))
 		}
 		if !slices.Contains(files, c) { // "a.go" and "./a.go" are one file
 			files = append(files, c)
 		}
 	}
 
 	t := &Task{
 		ID:              id,
 		Title:           h.title,
 		Depth:           depth,
 		Parent:          parent,
 		Files:           files,
 		Produces:        raw.Produces,
 		Consumes:        raw.Consumes,
 		Test:            raw.Test,
 		IntegrationTest: raw.IntegrationTest,
+		Heavy:           raw.Heavy,
 		OpenQuestions:   raw.OpenQuestions,
 		Risk:            risk,
 		RiskDeclared:    raw.Risk != nil,
 		Section:         strings.Join(lines[h.idx:end], "\n"),
 		SectionLines:    end - h.idx,
 		HeadingLine:     line,
 		BlockLine:       bl,
 	}
 	p.Tasks[id] = t
 	p.Order = append(p.Order, id)
 	if depth > 1 {
 		pt := p.Tasks[parent]
 		pt.Children = append(pt.Children, id)
 	}
 	return nil
 }
 
 // parseRisk checks the risk tags of one spindle-task block against the fixed
 // vocabulary and rejects repeats. Errors point at the risk key's line.
diff --git a/internal/plan/plan.go b/internal/plan/plan.go
index d35f9e2..c81dfff 100644
--- a/internal/plan/plan.go
+++ b/internal/plan/plan.go
@@ -6,29 +6,31 @@ import "github.com/stanlrt/spindle/internal/model"
 // Task is one node of a plan's task tree.
 type Task struct {
 	ID              model.TaskID
 	Title           string
 	Depth           int
 	Parent          model.TaskID
 	Children        []model.TaskID
 	Files           []string
 	Produces        []string
 	Consumes        []string
 	Test            string
 	IntegrationTest string
-	OpenQuestions   []string
+	// Heavy marks the task's command heavy: a leaf's Test, a parent's IntegrationTest. Its run lines carry spindle run --heavy.
+	Heavy         bool
+	OpenQuestions []string
 	// Risk lists the risk tags a leaf declares; empty when the key is absent.
 	Risk []model.RiskTag
 	// RiskDeclared reports whether the block sets the risk key, even as [].
 	RiskDeclared bool
 	// Section is the raw text of the task's own section: the heading and the
 	// spindle-task block, up to the next task heading of any depth.
 	Section string
 	// SectionLines is the number of lines in Section.
 	SectionLines int
 	// HeadingLine is the 1-based line of the task heading.
 	HeadingLine int
 	// BlockLine is the 1-based line of the spindle-task block's opening fence.
 	BlockLine int
 }
 
 // Plan is a parsed plan file.
