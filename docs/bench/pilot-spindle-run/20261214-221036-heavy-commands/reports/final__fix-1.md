+++
status = "done-with-concerns"
files_changed = ["skills/writing-plans/SKILL.md"]
tests = """
$ go test ./skills/...
ok  	github.com/stanlrt/spindle/skills	0.003s
"""
concerns = [
  "final__refactor minor (declined by the reviewer): remove the exported pass-throughs in internal/jobs (StartExclusive, jobs.ValidExclusive). Left as is; the reviewer marked this for a human decision and it is outside the brief.",
  "final__refactor minor task-1.2-F-1 (internal/config/load.go:348): the exclusive-rule text is a second literal copy of internal/jobs/command.go:118. Not in the brief's list, so not changed.",
  "final__refactor minor task-1.3-F-1 (internal/jobs/command.go:234): exclusiveText now also returns heavy markers but is named and documented as excl-only; the comment at command.go:155 names StartExclusive. Not in the brief's list, so not changed.",
  "final__refactor minor (internal/jobs/jobs.go:173): StartWith doc describes the StartExclusive wrapper; lock semantics sit on the wrapper. Not in the brief's list, so not changed.",
  "final__refactor minor (internal/engine/record.go:261): Run section repeats p.leaf(s.Task) instead of reusing task. Not in the brief's list, so not changed.",
  "final__review minors still open, all outside the brief's list: internal/plan/heavy_test.go:23 and internal/plan/diff_test.go:202/209 (test coverage); internal/config/heavy_test.go:58; internal/graph/joblines_test.go:110; internal/jobs/command.go:234 and heavy_test.go:96/115; docs/specs/2026-12-13-spindle-design.md:88 and :1449 (doc wording); templates/task-reviewer.md:18, final-reviewer.md:17 and refactor-reviewer.md:13 (--heavy missing from reviewer run rails, a plan-scope gap). None changed.",
]
friction = [
  "the brief lists no minor findings and no ## Run line; the minors in the reviewer reports were therefore left open, and the only in-scope fix was the important finding",
  "the input reports reuse finding ids such as F-1 across tasks, so ids cannot be matched across reports",
]
+++

Fixed: final__refactor important finding (skills/writing-plans/SKILL.md:95). The rule had been narrowed from "Do not stop for plan approval." to "Do not stop for approval.", which let it read as overriding the spindle skill's human-step stops. Restored the word "plan". The line is back to the base wording; the body is 499 of the 500-word limit.

Not applied: the minor findings listed in the concerns field. The brief names none of them, and the template only binds the minors the brief lists. The reviewer already marked the declined item (removing exported pass-throughs in internal/jobs) for a human decision.

Self-review: the diff is one word on one line (`git diff --stat`: 1 file, 1 insertion, 1 deletion). Nothing committed or staged. No jobs started; no background processes to stop. The skill word-count and banned-name checks in skills/skills_test.go cover the amended file and pass.

Tests: `go test ./skills/...` passes; output is in the tests field.
