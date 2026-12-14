+++
status = "done-with-concerns"
files_changed = ["internal/jobs/jobs.go", "internal/jobs/wait.go"]
tests = """
$ gofmt -l internal/jobs/        (no output: clean)
$ go vet ./internal/jobs/        (no output: clean)
$ go test ./internal/jobs/
ok  	github.com/stanlrt/spindle/internal/jobs	52.272s
"""
concerns = [
  "final/refactor__a1#4 (minor), third part not done in full: the StartExclusive doc now reads 'StartExclusive is StartWith with only exclusive names' and the lock contract lives on StartWith, but the wrapper-wiring question (point the wrappers at StartWith in callers) is left to the declined item below.",
  "Declined item (major scope, human decision): removing the exported pass-throughs StartExclusive and Start, and the alias jobs.ValidExclusive (jobs.go, exclusive.go:34). Not touched; it removes exported functions and needs the human's call.",
  "task-1.2/F-1 (minor, plan-mandated text): model.ExclusiveRule still omits the leading-character, clean-path and no-comma rules of ValidExclusive. The literal is mandated by the plan and pinned by internal/config/heavy_test.go:72 and internal/jobs/exclusive_cmd_test.go:21, so changing it changes plan-pinned tests. Not applied.",
  "Minor test-coverage findings not listed in the brief (the brief lists no minors): internal/plan/heavy_test.go:23, internal/jobs/heavy_test.go:96/102/115, internal/graph/joblines_test.go:110, internal/plan/diff_test.go:202/209, internal/config/heavy_test.go:58. Not applied.",
  "Spec and template minors not listed in the brief: docs/specs/2026-12-13-spindle-design.md:88 and :1449, templates/task-reviewer.md:18, final-reviewer.md:17, refactor-reviewer.md:13. Not applied; the template gap is outside the plan's writer-template scope per the review.",
  "Brief friction: the brief gives no ## Run line and no step id, so the test run used a direct 'go test' (short, about 52 s) rather than spindle run --step. No job was started; spindle jobs shows 0 running.",
]
friction = ["the brief gives no ## Run line and no step id, and lists no minors to fix, so the minor set was chosen from the two input reports"]
+++

Fixed: final/refactor__a1#4 (minor, doc only), internal/jobs/jobs.go. The StartExclusive doc is now one line, 'StartExclusive is StartWith with only exclusive names.' The full lock contract (each name must pass ValidExclusive; the supervisor takes each lock before Admit and the child and keeps it until return; a name the parent holds via SPINDLE_EXCLUSIVE with the parent alive in jobsDir is not locked again, so a nested job never waits on its own parent) moved onto the StartWith doc. Behavior unchanged.

Fixed: review a3 wait.go:100 stale name (minor, comment only), internal/jobs/wait.go. 'A record read before StartExclusive wrote the supervisor's pid' now says StartWith.

Not applied: the declined major-scope item, task-1.2/F-1 message text, and the minor test and spec findings listed in concerns. Reasons are in concerns.

Tests: gofmt and vet are clean on internal/jobs; go test ./internal/jobs/ passes (ok, 52.272s). This is a comment-only change, so no behavior test was added. Self-review: the edits add no symbols, change no code paths, and keep the existing StartExclusive and StartWith signatures. Nothing committed; git state unchanged apart from the two files.
