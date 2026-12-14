# Review package: 61a0cf66648ff44398f06e1ed5abc068019b29a5..83bb83e65724c41accdf9679553bfa8f8afe48fb
# Scoped to: :(literal)internal/graph/rules.go :(literal)internal/graph/joblines_test.go :(literal)internal/engine/record.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/engine/record.go       |  4 +++-
 internal/graph/joblines_test.go | 27 ++++++++++++++++++++++++++-
 internal/graph/rules.go         | 22 ++++++++++++++++++----
 3 files changed, 47 insertions(+), 6 deletions(-)

## Diff
diff --git a/internal/engine/record.go b/internal/engine/record.go
index a28e623..425d001 100644
--- a/internal/engine/record.go
+++ b/internal/engine/record.go
@@ -188,100 +188,102 @@ func (p *pass) previousReviewedPlan() string {
 // writeBrief writes the brief (and review package) of an agent step and sets
 // the step's brief and report paths.
 func (p *pass) writeBrief(a *graph.Action, rec *state.StepRecord, tree string) error {
 	s := &a.Step
 	var parts []string
 	task := p.leaf(s.Task)
 	switch {
 	case (graph.IsWriter(s.Role) || s.Role == model.RoleTaskReviewer || s.Role == model.RolePlanConsultant) && task != nil:
 		text, err := review.Brief(p.ctx, p.repo, p.plan, s.Task, "", p.cfg.Review.InstructionFiles)
 		if err != nil {
 			return err
 		}
 		parts = append(parts, strings.TrimRight(text, "\n"))
 	case s.Role == model.RolePlanReviewer:
 		// A fixed result arrives as a proposed plan in the step dir of this
 		// attempt (S11.1, S17.4); a new episode or attempt gets a new path.
 		proposed := p.store.ProposedPlanPath(s.ID, rec.Attempt)
 		if err := os.MkdirAll(filepath.Dir(proposed), 0o755); err != nil {
 			return err
 		}
 		text := "# Plan review\n\nPlan: " + p.rs.PlanPath + "\n\nProposed plan: " + proposed
 		if prev := p.previousReviewedPlan(); prev != "" {
 			text += "\n\nPrevious reviewed plan: " + prev
 		}
 		parts = append(parts, text+
 			"\n\nTo report fixed, write the full fixed plan to the proposed plan path and run spindle plan check on it first.")
 	default:
 		parts = append(parts, "# "+s.ID)
 	}
 	if s.Reason != "" {
 		parts = append(parts, "## Reason\n\n"+s.Reason)
 	}
 	if len(rec.Inputs) > 0 {
 		parts = append(parts, "## Inputs\n\n- "+strings.Join(rec.Inputs, "\n- "))
 	}
 	if s.Role != model.RoleController {
 		parts = append(parts, searchSection(p.cfg.HarnessCaps(p.cfg.Harness).NestedSearch))
 	}
 	switch s.Role {
 	case model.RoleTaskReviewer, model.RoleFinalReviewer, model.RoleRefactorReviewer:
 		if open := p.openFindingLines(s.ID); len(open) > 0 {
 			parts = append(parts, "## Open findings\n\nThese findings of earlier attempts are open. When you report one again, give it the same id.\n\n- "+
 				strings.Join(open, "\n- "))
 		}
 		base, firstParent := briefBase(*a, p.rs)
 		opts := review.PackageOptions{Base: base, FirstParent: firstParent, Head: tree, Cap: max(p.cfg.Review.ContextCap, 1), InstructionFiles: p.cfg.Review.InstructionFiles}
 		if s.Role == model.RoleTaskReviewer && task != nil {
 			if it := p.rs.Items[s.Task]; it != nil && it.BaseTree != "" {
 				opts.Base, opts.FirstParent = it.BaseTree, false
 			}
 			opts.Paths = lit(task.Files)
 		}
 		text, err := review.BuildPackage(p.ctx, p.repo, opts)
 		if err != nil {
 			return err
 		}
 		pkg := p.store.PackagePath(s.ID, rec.Attempt)
 		if err := os.WriteFile(pkg, []byte(text), 0o644); err != nil {
 			return err
 		}
 		parts = append(parts, "## Review package\n\n"+pkg)
 	case model.RoleImplementer, model.RoleFixer, model.RolePlanReviewer, model.RoleUIText,
 		model.RoleUIVision, model.RolePlanConsultant, model.RoleController:
 		// No review package for these roles.
 	}
 	if graph.IsWriter(s.Role) {
 		cmds, err := p.runCommands(s, rec, tree)
 		if err != nil {
 			return err
 		}
 		if len(cmds) > 0 {
 			shell := p.cfg.Commands.ShellArgv(runtime.GOOS)
 			lines := make([]string, len(cmds))
+			leaf := p.leaf(s.Task)
+			heavy := leaf != nil && leaf.Heavy
 			for i, c := range cmds {
-				lines[i] = graph.RunLine(s.ID, shell, c)
+				lines[i] = graph.RunLine(s.ID, shell, c, heavy)
 			}
 			tail := "Copy this line; never type a step id."
 			if len(lines) > 1 {
 				tail = "Copy these lines; never type a step id."
 			}
 			parts = append(parts, "## Run\n\n"+strings.Join(lines, "\n")+"\n\n"+tail)
 		}
 	}
 	path := p.store.BriefPath(s.ID, rec.Attempt)
 	if err := os.WriteFile(path, []byte(strings.Join(parts, "\n\n")+"\n"), 0o644); err != nil {
 		return err
 	}
 	s.Brief = path
 	if s.Role != model.RoleController {
 		s.Report = p.store.ReportPath(s.ID, rec.Attempt)
 	}
 	return nil
 }
 
 // runCommands lists the commands the Run section of a writer brief offers,
 // each run under the writer's own step id (R12). A final fix wave gets the
 // command of every gate that applies to the branch at tree, in walker.gates
 // order; a parent fix gets the command its parent check runs over the fix's
 // scope, or none when the parent has no integration test; a leaf writer gets
 // its test.
diff --git a/internal/graph/joblines_test.go b/internal/graph/joblines_test.go
index 51badd4..1787111 100644
--- a/internal/graph/joblines_test.go
+++ b/internal/graph/joblines_test.go
@@ -1,13 +1,14 @@
 package graph
 
 import (
+	"strings"
 	"testing"
 
 	"github.com/stanlrt/spindle/internal/jobs"
 	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/state"
 )
 
 func TestDecideJobLines(t *testing.T) {
 	deadline := at(130)
 	tests := []struct {
@@ -89,15 +90,39 @@ func TestStaleJobEmitsNoStop(t *testing.T) {
 	in.Jobs = []jobs.Job{j}
 	in.JobAlive["j1"], in.JobState["j1"] = true, "running"
 	for _, a := range Decide(in).Ready {
 		if a.Step.ID == "job-j1/stop" {
 			t.Errorf("stale job emitted %s", a.Step.ID)
 		}
 	}
 }
 
 func TestRunLine(t *testing.T) {
-	got := RunLine("task-1/code-check", []string{"sh", "-c"}, "go test ./...")
+	got := RunLine("task-1/code-check", []string{"sh", "-c"}, "go test ./...", false)
 	if want := "spindle run --step task-1/code-check -- sh -c 'go test ./...'"; got != want {
 		t.Errorf("RunLine = %q, want %q", got, want)
 	}
+	got = RunLine("task-1/code-check", []string{"sh", "-c"}, "go test ./...", true)
+	if want := "spindle run --step task-1/code-check --heavy -- sh -c 'go test ./...'"; got != want {
+		t.Errorf("heavy RunLine = %q, want %q", got, want)
+	}
+}
+
+func TestCommandHeavy(t *testing.T) {
+	for _, heavy := range []bool{true, false} {
+		in := checkingInput()
+		in.Plan.Tasks["1"].Heavy = heavy
+		w := &walker{in: in, seen: map[string]bool{}}
+		if got := strings.Contains(w.command("task-1/code-check", "1", "make check").Step.Run, " --heavy "); got != heavy {
+			t.Errorf("heavy=%v: code check has --heavy = %v", heavy, got)
+		}
+		if strings.Contains(w.command(GateStep("g"), "", "make gate").Step.Run, "--heavy") {
+			t.Errorf("heavy=%v: gate has --heavy", heavy)
+		}
+	}
+	in := checkingInput()
+	in.Plan = nil
+	w := &walker{in: in, seen: map[string]bool{}}
+	if strings.Contains(w.command("task-1/code-check", "1", "make check").Step.Run, "--heavy") {
+		t.Error("nil plan: --heavy")
+	}
 }
diff --git a/internal/graph/rules.go b/internal/graph/rules.go
index d9a350e..6513a4c 100644
--- a/internal/graph/rules.go
+++ b/internal/graph/rules.go
@@ -405,26 +405,40 @@ func (w *walker) agent(id string, role model.Role, task model.TaskID, files []st
 func (w *walker) human(id, reason string) model.Step {
 	return model.Step{ID: id, Kind: model.StepKindHuman, Statuses: answeredStatus, Reason: reason}
 }
 
 func (w *walker) auto(id, routine string, task model.TaskID) Action {
 	return Action{Step: model.Step{ID: id, Kind: model.StepKindAuto, Task: task}, Auto: routine}
 }
 
 func (w *walker) command(id string, task model.TaskID, cmd string) Action {
 	return Action{Step: model.Step{ID: id, Kind: model.StepKindCommand, Task: task, Statuses: commandStatuses,
-		Run: RunLine(id, w.in.Cfg.Commands.ShellArgv(runtime.GOOS), cmd)}}
+		Run: RunLine(id, w.in.Cfg.Commands.ShellArgv(runtime.GOOS), cmd, w.heavy(task))}}
 }
 
-// RunLine returns the command that runs cmd as step through spindle run.
-func RunLine(step string, shell []string, cmd string) string {
-	return "spindle run --step " + step + " -- " + shellLine(shell, cmd)
+// heavy reports whether the plan task is marked heavy. A gate has no task.
+func (w *walker) heavy(task model.TaskID) bool {
+	if task == "" || w.in.Plan == nil {
+		return false
+	}
+	t := w.in.Plan.Tasks[task]
+	return t != nil && t.Heavy
+}
+
+// RunLine returns the command that runs cmd as step through spindle run. A
+// heavy command carries --heavy, so the machine's load policy applies.
+func RunLine(step string, shell []string, cmd string, heavy bool) string {
+	flag := ""
+	if heavy {
+		flag = "--heavy "
+	}
+	return "spindle run --step " + step + " " + flag + "-- " + shellLine(shell, cmd)
 }
 
 func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
 
 // shellWord returns s as one shell word: as is when it is not empty and holds
 // only plain runes, else single-quoted.
 func shellWord(s string) string {
 	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !isPlainShellRune(r) }) < 0 {
 		return s
 	}
