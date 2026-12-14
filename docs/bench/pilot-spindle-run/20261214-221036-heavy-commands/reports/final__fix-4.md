+++
status = "done-with-concerns"
files_changed = ["internal/jobs/jobs.go"]
tests = """
$ spindle run --step final/fix-4 -- go vet ./internal/jobs/   (job jmxnvdbpb)
exit 0, no output
$ gofmt -l internal/jobs/
(no output, exit 0)
"""
concerns = [
  "Carried-over minor findings not fixed in this pass, because the brief lists no minor findings beyond the two review reports and each one lives in a file outside the fix-3 delta: test coverage gaps (internal/plan/heavy_test.go:23, internal/jobs/heavy_test.go:96 and :115, internal/graph/joblines_test.go:110, internal/plan/diff_test.go:202 and :209, internal/config/heavy_test.go:58); the narrowed ExclusiveRule text (internal/model/exclusive.go:13, plan-mandated); spec wording (docs/specs/2026-12-13-spindle-design.md:88 and :1449); and the reviewer templates still giving the run form without --heavy (templates/task-reviewer.md:18, final-reviewer.md:17, refactor-reviewer.md:13). Controller can decide whether these go into a separate fix pass.",
  "Declined refactor item (exported pass-throughs StartExclusive and jobs.ValidExclusive) is a scope decision for a human, not a fix in this pass.",
  "Installed spindle binary rejects the --heavy flag (flag provided but not defined), so the Go check ran in its plain form, per the brief's Run line. Spec says Go compile and test runs use --heavy; the installed binary may be older than HEAD.",
]
friction = [
  "the brief gives no ## Run line; the fixer template's form spindle run --step <id> -- <cmd> was used with step final/fix-4",
  "spindle run --heavy is documented in the spec and in recent commits but the installed spindle binary at armc-bin does not accept it",
  "the brief names no minor findings to fix; the fix scope had to be inferred from the two review reports",
]
+++

Fixed: the duplicated lock-timing sentence in the StartWith doc comment (internal/jobs/jobs.go, the lines after "takes the locks o.Exclusive names"). Both the review (final/review__a4, minor, jobs.go:171) and the refactor (final/refactor__a4, minor, jobs.go:169) flagged it. The sentence "The supervisor takes each lock before Admit and the child, and keeps it until it returns." repeated the clause above it, so it was removed. "Each name must pass ValidExclusive." stays, and the paragraph is reflowed. The comment is the only change; no code or signature changed.

Evidence of the fix: `sed -n 166,176p internal/jobs/jobs.go` shows the single lock-timing statement. `gofmt -l internal/jobs/` prints nothing. `spindle run --step final/fix-4 -- go vet ./internal/jobs/` (job jmxnvdbpb) exited 0 with empty output.

Not applied: the other open minors in the review (listed in concerns). They are carried from earlier rounds in files outside this fix's delta, and the brief names no minor findings for this pass.

Self-review: the diff touches only the StartWith doc comment. Completeness: the one finding this pass was asked to fix is addressed. Enclosing code: the wrapper StartExclusive and the StartWith body are unchanged. YAGNI: no code added. Real tests: go vet is a compile-level check for a comment-only change, so it is not a behavior test. Pristine output: vet printed nothing.

Nothing committed; the change is in the working tree only.
