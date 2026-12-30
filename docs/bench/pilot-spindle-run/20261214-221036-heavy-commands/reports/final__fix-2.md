+++
status = "done-with-concerns"
files_changed = ["internal/engine/record.go", "internal/jobs/command.go", "internal/jobs/jobs.go", "internal/model/exclusive.go", "internal/config/load.go"]
tests = """
$ gofmt -l internal/model internal/config internal/jobs internal/engine
(no output)
$ go build ./...
(no output, exit 0)
$ go vet ./internal/model/ ./internal/config/ ./internal/jobs/ ./internal/engine/
(no output)
$ go test -count=1 ./internal/model/ ./internal/config/ ./internal/jobs/
ok  	github.com/stanlrt/spindle/internal/model	0.009s
ok  	github.com/stanlrt/spindle/internal/config	0.178s
ok  	github.com/stanlrt/spindle/internal/jobs	46.381s
$ go test -count=1 -run 'Brief|RunCommands|Golden' ./internal/engine/
ok  	github.com/stanlrt/spindle/internal/engine	5.211s
"""
concerns = [
  "task-1.2-F-1 (minor, internal/config/load.go:348): applied as one shared constant model.ExclusiveRule used by config and jobs. Error text is unchanged, so the existing literal assertions still pass. The constant covers only the human text, not the leading-character, clean-path and no-comma parts of model.ValidExclusive; the review's narrower form was kept.",
  "task-1.3-F-1 (minor, internal/jobs/command.go:234): applied as rename exclusiveText -> jobMarks, doc now describes heavy and excl marks, and the start-lock comment at command.go:155 now names StartWith.",
  "final/refactor a1 #4 (minor, internal/jobs/jobs.go:173): applied. StartWith now carries the lock semantics and says jobs knows no policy. Job.Exclusive now points at StartWith. The StartExclusive wrapper's doc was left as it was.",
  "final/refactor a1 #5 (minor, internal/engine/record.go:261): applied as heavy := task != nil && task.Heavy, reusing the task already looked up at record.go:193.",
  "NOT APPLIED, minor, test gaps, out of this fix's scope: internal/plan/heavy_test.go:23 (no heavy-without-test case), internal/jobs/heavy_test.go:96 and :102 and :115 (js[0] without a length check, dropped ReadFile error, weak prefix check), internal/graph/joblines_test.go:110 (no heavy parent case), internal/plan/diff_test.go:202 and :209 (heavy compare cases weak), internal/config/heavy_test.go:58 (single-pass ordering case). Reason: the brief names no minor list, and these are test additions, not doc or naming fixes. Left for a follow-up.",
  "NOT APPLIED, minor, docs: docs/specs/2026-12-13-spindle-design.md:88 (command table row lacks --heavy) and :1449 ('raw flock form' with no form spelled out). Reason: outside the files this fix owns and needs the controller's call on the plan-mandated wording.",
  "NOT APPLIED, minor, templates: templates/task-reviewer.md:18, final-reviewer.md:17 and refactor-reviewer.md:13 give the run form without --heavy, while the spec says agents run every Go compile, test or lint with --heavy. Reason: the templates are not files this fix owns, and the review marks this as a plan defect. Needs a controller decision.",
  "DECLINED by the refactor reviewer, for the human: remove the exported pass-throughs in internal/jobs (StartExclusive, jobs.ValidExclusive). Major scope, so it was not done here.",
]
friction = ["the brief names no minor findings; the open list was taken from the two a2 reports' Still-open items, which needed a judgment on which were local"]
+++

Fixed: the four local items that the a2 refactor review gave an exact fix for, and the duplicated exclusive-rule text (task-1.2-F-1). The changes are: record.go now reuses `task` for the heavy check; `exclusiveText` is renamed `jobMarks` with its doc and the StartExclusive comment corrected to StartWith; the StartWith doc now carries the lock semantics; and the rule text lives once in `model.ExclusiveRule`, used by config/load.go and jobs/command.go. Error text is unchanged, so the existing literal test assertions still pass.

Not applied: the test-coverage minors, the two spec doc lines, the three reviewer templates' missing --heavy, and the declined pass-through removal. Each is listed in concerns with its reason.

Tests: scoped only, as above. No whole-suite or whole-repo lint was run. I started no jobs; `spindle jobs` shows only earlier exited jobs. Changes are uncommitted.
