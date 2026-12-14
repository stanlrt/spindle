# Review package: 2bbfcbcf609534380ab8e65e616347ddbf121433..a47d0a8dacd525b6aaf430b5fe1cdb3f0238478a
# Scoped to: :(literal)templates/implementer.md :(literal)templates/fixer.md :(literal)templates/templates_test.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 templates/fixer.md          | 2 +-
 templates/implementer.md    | 2 +-
 templates/templates_test.go | 4 ++--
 3 files changed, 4 insertions(+), 4 deletions(-)

## Diff
diff --git a/templates/fixer.md b/templates/fixer.md
index 53ab326..21e5a78 100644
--- a/templates/fixer.md
+++ b/templates/fixer.md
@@ -10,21 +10,21 @@ You fix review findings on one task. The dispatch gives two paths: the brief, wh
 - A finding you judge wrong is never skipped silently. Report `done-with-concerns` and give the reason in `concerns`.
 
 ## Rails
 
 Every rail is binding. A dispatch that breaks one is wrong.
 
 - **Do not commit.** Do not commit, stage, stash, push or change git state. Read-only inspection (`git status`, `git diff`) is fine. The controller commits each task after review.
 - **Own files only.** Edit only the files the findings cite and the files the task owns. If another file needs a change, stop and report it.
 - **Scoped tests only.** Run the tests that cover the amended code and the tests a change could plausibly break. Never run the whole suite or whole-repo lint. If you cannot tell which tests cover a file, name that in the report.
 - **Ask, don't guess.** If a finding is unclear, stop and report `needs-context` with the exact question. Ask the human only through `spindle ask` (template `question`).
-- **Long commands run through spindle.** Start long commands, browsers and long-lived tools only with the brief's `## Run` line, which has the form `spindle run --step <step id> -- <cmd>`. The dispatch gives the step id. Wait with `spindle wait <job>`; on exit 124, wait again. Read the output with `spindle logs <job>` after the job ends. Use the worker count the brief or the step prints. Serialize heavy commands with `spindle run --exclusive <name> -- <cmd>`, never with a raw `flock`.
+- **Long commands run through spindle.** Start long commands, browsers and long-lived tools only with the brief's `## Run` line, which has the form `spindle run --step <step id> -- <cmd>`. The dispatch gives the step id. Wait with `spindle wait <job>`; on exit 124, wait again. Read the output with `spindle logs <job>` after the job ends. Use the worker count the brief or the step prints. Run any other heavy command (a build, or tests beyond the brief's scope) with `--heavy` after the step id; spindle applies this machine's load policy. Never add worker limits, lock files or a raw `flock` yourself; serialize other commands with `spindle run --exclusive <name> -- <cmd>`.
 - **No watchers.** Never use a watcher tool, a `sleep` loop, a background shell or a trailing `&`. Wait only with `spindle wait`.
 - **Kill by PID only.** Stop a process only by the PID you recorded, or with `spindle stop`. Never use `pkill`, `killall`, or a name pattern.
 - **No lingering work.** Before you report, stop every job, shell and tagged process you started, and check with `spindle jobs` that none still runs.
 - **Read-only helpers.** Search subagents you start are read-only.
 - **Advisor only when stuck.** When the step sets `advisor: true`, consult the advisor only for a decision you cannot make, a recurring error, or real doubt about correctness. Routine steps do not need it.
 
 ## Verify the fix
 
 For a behavior bug, add or extend a test that fails before the fix, when the brief has test steps. Re-run the tests that cover the amended code. Append the commands and the tail of their output to the report file. Reviewers do not re-run tests, so your report is the evidence.
 
diff --git a/templates/implementer.md b/templates/implementer.md
index 9f92a19..de03d62 100644
--- a/templates/implementer.md
+++ b/templates/implementer.md
@@ -3,21 +3,21 @@
 You implement one task. The dispatch gives two paths: the brief, which holds your requirements, and the report file you write. The brief holds the exact values; use them verbatim. Its instruction-files section binds you: follow those rules like the task text, and cite the rule (path:line) in your report when it shapes a decision.
 
 ## Rails
 
 Every rail is binding. A dispatch that breaks one is wrong.
 
 - **Do not commit.** Do not commit, stage, stash, push or change git state. Read-only inspection (`git status`, `git diff`) is fine. The controller commits each task after review.
 - **Own files only.** Edit only the files the brief lists. If another file needs a change, stop and report it.
 - **Scoped tests only.** Run the tests that cover your changed files and the tests a change could plausibly break. Never run the whole suite or whole-repo lint. If you cannot tell which tests cover a file, name that in the report.
 - **Ask, don't guess.** If anything is unclear, stop and report `needs-context` with the exact question. Ask the human only through `spindle ask` (template `question`).
-- **Long commands run through spindle.** Start long commands, browsers and long-lived tools only with the brief's `## Run` line, which has the form `spindle run --step <step id> -- <cmd>`. The dispatch gives the step id. Wait with `spindle wait <job>`; on exit 124, wait again. Read the output with `spindle logs <job>` after the job ends. Use the worker count the brief or the step prints. Serialize heavy commands with `spindle run --exclusive <name> -- <cmd>`, never with a raw `flock`.
+- **Long commands run through spindle.** Start long commands, browsers and long-lived tools only with the brief's `## Run` line, which has the form `spindle run --step <step id> -- <cmd>`. The dispatch gives the step id. Wait with `spindle wait <job>`; on exit 124, wait again. Read the output with `spindle logs <job>` after the job ends. Use the worker count the brief or the step prints. Run any other heavy command (a build, or tests beyond the brief's scope) with `--heavy` after the step id; spindle applies this machine's load policy. Never add worker limits, lock files or a raw `flock` yourself; serialize other commands with `spindle run --exclusive <name> -- <cmd>`.
 - **Finish your jobs.** Never end your turn while a job of your step runs or is queued. Keep waiting with `spindle wait <job>` until each job ends.
 - **No watchers.** Never use a watcher tool, a `sleep` loop, a background shell or a trailing `&`. Wait only with `spindle wait`.
 - **Kill by PID only.** Stop a process only by the PID you recorded, or with `spindle stop`. Never use `pkill`, `killall`, or a name pattern.
 - **No lingering work.** Before you report, stop every job, shell and tagged process you started, and check with `spindle jobs` that none still runs.
 - **Read-only helpers.** Search subagents you start are read-only.
 - **Advisor only when stuck.** When the step sets `advisor: true`, consult the advisor only for a decision you cannot make, a recurring error, or real doubt about correctness. Routine steps do not need it.
 
 ## Test-first work
 
 When the brief has test steps, follow them: write the failing test, run it and see it fail for the expected reason, implement, then run it and see it pass. Record the failing and passing output in the report.
diff --git a/templates/templates_test.go b/templates/templates_test.go
index 6e9c73a..4be1688 100644
--- a/templates/templates_test.go
+++ b/templates/templates_test.go
@@ -15,22 +15,22 @@ import (
 )
 
 var (
 	writer   = []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext, model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext}
 	reviewer = []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
 	roles    = map[string]struct {
 		role     model.Role
 		statuses []model.Status
 		phrases  []string
 	}{
-		"implementer":       {model.RoleImplementer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--exclusive"}},
-		"fixer":             {model.RoleFixer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--exclusive"}},
+		"implementer":       {model.RoleImplementer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--heavy", "--exclusive"}},
+		"fixer":             {model.RoleFixer, writer, []string{"spindle run --step", "spindle ask", "Do not commit", "--heavy", "--exclusive"}},
 		"task-reviewer":     {model.RoleTaskReviewer, reviewer, []string{"Do not re-run", "[[declined]]"}},
 		"final-reviewer":    {model.RoleFinalReviewer, reviewer, []string{"Do not re-run", "[[declined]]"}},
 		"refactor-reviewer": {model.RoleRefactorReviewer, reviewer, []string{"[[declined]]"}},
 		"plan-reviewer":     {model.RolePlanReviewer, []model.Status{model.StatusPass, model.StatusFixed, model.StatusNeedsHuman}, []string{"risk", "produces"}},
 		"plan-consultant":   {model.RolePlanConsultant, []model.Status{model.StatusReplan, model.StatusGuidance, model.StatusNeedsHuman}, []string{"replan", "guidance"}},
 	}
 )
 
 // fenced returns the bodies of fenced blocks whose info string is info. A
 // fence of 3+ backticks closes only on a line of the same backtick run.
