# Review package: d878896b1019cd58a19fa86892cc61ad9956381a..0f8947339ef3cd5cfb1218225d16d6b074fe8c2c
# Scoped to: :(literal)internal/engine/brief_run_test.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/engine/brief_run_test.go | 47 +++++++++++++++++++++++++++++++++++++++
 1 file changed, 47 insertions(+)

## Diff
diff --git a/internal/engine/brief_run_test.go b/internal/engine/brief_run_test.go
index f1baf69..efbb6ae 100644
--- a/internal/engine/brief_run_test.go
+++ b/internal/engine/brief_run_test.go
@@ -81,10 +81,57 @@ func TestBriefRunLineFinalFix(t *testing.T) {
 	b, err := os.ReadFile(e.step(d, "final/fix-1").Brief)
 	if err != nil {
 		t.Fatal(err)
 	}
 	want := "\n\n## Run\n\nspindle run --step final/fix-1 -- sh -c 'make lint'\n" +
 		"spindle run --step final/fix-1 -- sh -c 'make unit'\n\nCopy these lines; never type a step id.\n"
 	if !strings.HasSuffix(string(b), want) {
 		t.Errorf("final fix brief does not end with the gate run lines:\n%s", b)
 	}
 }
+
+// TestBriefRunLineHeavy checks that a heavy leaf's implement brief ends with
+// a run line carrying --heavy, and that its code-check step runs with the
+// same flag.
+func TestBriefRunLineHeavy(t *testing.T) {
+	e := newEnv(t)
+	e.startPlan(tk{"1", "One", files("a.txt"), "test = \"true\"\nheavy = true\nrisk = []\n"})
+	d := e.next()
+	b, err := os.ReadFile(e.step(d, "task-1/implement").Brief)
+	if err != nil {
+		t.Fatal(err)
+	}
+	want := "\n\n## Run\n\nspindle run --step task-1/implement --heavy -- sh -c 'true'\n\nCopy this line; never type a step id.\n"
+	if !strings.HasSuffix(string(b), want) {
+		t.Errorf("implement brief does not end with the heavy run line:\n%s", b)
+	}
+
+	e.write("a.txt", "1\n")
+	e.agentDone(d, "task-1/implement", writerDone)
+	cc := e.step(e.next(), "task-1/code-check")
+	if wantRun := "spindle run --step task-1/code-check --heavy -- sh -c 'true'"; cc.Run != wantRun {
+		t.Errorf("code-check Run = %q, want %q", cc.Run, wantRun)
+	}
+}
+
+// TestBriefRunLineNotHeavy checks that a leaf without heavy gets run lines
+// with no --heavy flag, in its implement brief and its code-check step.
+func TestBriefRunLineNotHeavy(t *testing.T) {
+	e := newEnv(t)
+	e.startPlan(tk{"1", "One", files("a.txt"), "test = \"true\"\nrisk = []\n"})
+	d := e.next()
+	b, err := os.ReadFile(e.step(d, "task-1/implement").Brief)
+	if err != nil {
+		t.Fatal(err)
+	}
+	want := "\n\n## Run\n\nspindle run --step task-1/implement -- sh -c 'true'\n\nCopy this line; never type a step id.\n"
+	if !strings.HasSuffix(string(b), want) {
+		t.Errorf("implement brief does not end with the run line:\n%s", b)
+	}
+
+	e.write("a.txt", "1\n")
+	e.agentDone(d, "task-1/implement", writerDone)
+	cc := e.step(e.next(), "task-1/code-check")
+	if wantRun := "spindle run --step task-1/code-check -- sh -c 'true'"; cc.Run != wantRun {
+		t.Errorf("code-check Run = %q, want %q", cc.Run, wantRun)
+	}
+}
