+++
status = "pass"

[[declined]]
path = "internal/jobs/command.go"
reason = "the --heavy flag the new rail names is added by task 1.3; at tree a47d0a8 runMain defines only --step, --deadline and --exclusive (command.go:88-96), so whether the instruction works end to end is a branch-level check"

[[declined]]
path = "internal/graph/rules.go"
reason = "heavy run lines (spindle run --step <id> --heavy -- ...) come from task 2.3; the rail's unchanged sentence giving the Run line form is kept by the brief, and writers copy the brief's Run line as written (implementer.md:3)"
+++

## Spec compliance

- `templates/implementer.md:13` and `templates/fixer.md:20`: the old sentence `Serialize heavy commands with ... never with a raw flock.` is gone from both files. The brief's replacement sentence is in each file once, character for character. I checked this with a literal substring match of the brief text against each file, not by eye.
- `templates/templates_test.go:25-26`: the implementer and fixer phrase lists gain `--heavy` and keep `--exclusive`, as the brief asks.
- Review Focus:
  - Both templates carry the same sentence: confirmed.
  - The phrase test fails without `--heavy`: at HEAD, neither template contains the substring `--heavy` (`git show HEAD:templates/{implementer,fixer}.md | grep -- --heavy` matches only the old `--exclusive` lines). The check at `templates_test.go:88-91` is `strings.Contains`, so it would report `missing required phrase "--heavy"` without the edit. I reached this by reading the code and grepping HEAD, not by running the test against HEAD. No recorded run covers it, and no run was needed.
  - No other template line changes: the diff stat is 4 insertions and 4 deletions, one line in each template and two in the test.
- Missing: none. Extra: none. Misunderstood: none.

## Evidence read

- Implementer report: one green run of the brief's test command (job jmxnu7yof, exit 0, `ok github.com/stanlrt/spindle/templates`). No red run was recorded. The brief has no test steps, so the template does not require one.
- Controller gate: job jmxnu8e7o, step `task-3.1/code-check`, tree `a47d0a8dacd525b6aaf430b5fe1cdb3f0238478a` (the same tree as the review package), exit 0. Its log is a single `ok` line with no warnings, so the output is clean.
- Instruction files: the review package has no instruction-files section, and the repository has no `AGENTS.md` or `CLAUDE.md`, so no rules file binds these paths.

## Risks checked

- **`--exclusive` without `--step`.** The kept form `spindle run --exclusive <name> -- <cmd>` leaves out `--step`. `--step` is optional in `runMain` (`internal/jobs/command.go:88`, `:125`), so the instruction stays valid.
- **"Never add worker limits" vs. "Use the worker count the brief or the step prints."** These do not conflict. "yourself" limits the ban to limits the agent invents, and the brief's own `GOFLAGS`/`flock` test line stays allowed. That also answers the implementer's friction note.
- **Self-lock deadlock.** The plan's spec text (task 3.3) warns that a heavy command which takes the policy lock itself waits forever. `scripts/check.sh:7` takes `/tmp/go-heavy.lock` itself. A writer who ran it with `--heavy` under that policy would hang. The writer rails already forbid it, though. `scripts/check.sh:2` calls it the whole-project gate, and the "Scoped tests only" rail (`templates/implementer.md:10`, and the same rail in `templates/fixer.md`) forbids the whole suite and whole-repo lint. The new sentence also forbids adding a raw `flock` yourself. Not a finding.

## Strengths

- The edit is minimal and verbatim. No other lines in the templates moved.
- The phrase test pins the new behaviour (`--heavy`) and keeps the old guard (`--exclusive`), so dropping either sentence fragment fails the test.
- The implementer's report is honest that the red state was reasoned, not observed.

## Assessment

Task quality: ready. No findings.
