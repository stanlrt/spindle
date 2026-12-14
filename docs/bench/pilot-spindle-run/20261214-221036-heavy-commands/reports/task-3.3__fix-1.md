+++
status = "done"
files_changed = ["skills/writing-plans/SKILL.md", "docs/specs/2026-12-13-spindle-design.md"]
tests = """
$ spindle run --step task-3.3/fix-1 -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./skills/'
job jmxnuk5lk exit 0
$ spindle logs jmxnuk5lk
ok  	github.com/stanlrt/spindle/skills	0.004s
"""
concerns = []
friction = [
  "the brief's Run line puts a raw flock in the command; the fixer rail says never to add one yourself, so the brief line was copied as given",
  "the review's F-2 to F-4 are minors the brief does not list by name; fixed because they are gaps against R1, R2 and R5 of the run spec",
]
+++

Fixed: F-1 (important). Skill risk-tag test for cross-module-invariant restored to "a rule the task's tests cannot see" (was "a rule its tests miss"); concurrency tag restored to "touch the same state" (was "touch one state"). Two words cut elsewhere: "parent or leaf," from the spindle-task line (every task has one block, so the meaning is kept) and "Example (four-backtick fence):" shortened to "Example:" (the example's own fence shows the four backticks). Body word count is 498, under the 500 limit.

Fixed: F-2 (minor). Design spec §4.2 now reads "a change of `heavy` alone is a bookkeeping plan change (adopted without a plan review)".

Fixed: F-3 (minor). §3.5 Heavy commands bullet adds the R2 validation rules (env names are shell variable names, SPINDLE_* reserved, exclusive takes the --exclusive forms, a repo file setting [machine.heavy] is a config error). §4.2 adds "Absent means not heavy" (R1).

Fixed: F-4 (minor). §5.2-adjacent Go rule now reads "Plans mark Go builds, tests and lint runs `heavy = true`; agents run every Go compile, test or lint run with `spindle run --heavy`", restoring lint coverage.

Not changed: the §6 config sample and the user-only list (the review found them valid). No other files touched.

Tests: the brief's scoped command passes; the output is in the tests field.
