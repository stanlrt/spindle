+++
status = "pass-minor"
friction = [
  "the brief has no ## Inputs section although fix-1 ran, so this is a full review of the whole diff; the earlier findings F-1 to F-4 were checked as part of it",
  "the brief names R1-R5 but gives no run spec path; found at docs/spindle/2026-12-14-feat-heavy-commands/spec.md",
  "the package base a47d0a8 is a tree object, not a commit, so git log and merge-base cannot use it (git diff can)",
]

[[finding]]
severity = "minor"
path = "skills/writing-plans/SKILL.md"
line = 95
summary = "A word cut makes a rule wider. 'Do not stop for plan approval.' became 'Do not stop for approval.', and it follows 'follow the spindle skill', so an agent can read it as covering the whole run. Nothing in code or skills asks for approval today; spec:1364 plans a 'needs approval' network step. Restore 'plan' (+1 word; the body is at 498 of 500)."

[[finding]]
severity = "minor"
path = "docs/specs/2026-12-13-spindle-design.md"
line = 88
summary = "Plan-mandated. The command table row for spindle run still reads 'spindle run [--exclusive <name>]... -- <cmd>' and explains only --exclusive. --heavy, the new flag that takes the same machine-wide locks, is missing. The brief's decision list does not name this table."

[[finding]]
severity = "minor"
path = "docs/specs/2026-12-13-spindle-design.md"
line = 1449
summary = "'The raw flock form stays only for shells outside spindle' refers to a form the paragraph no longer gives. The old text gave 'flock /tmp/go-heavy.lock <cmd>' with GOFLAGS=-p=1 and GOMAXPROCS=2; a person in a shell outside spindle must now build it from the policy values."

[[declined]]
path = "internal/jobs"
reason = "R3 behaviour that §3.5 now states (env replaces inherited values, job tags win, the job record keeps heavy and env, spindle jobs shows heavy, a failed config load refuses the job) lives in other tasks' code; internal/jobs/command.go and jobs.go are still uncommitted work of another task"

[[declined]]
path = "internal/graph"
reason = "R4 (code check, parent check and writer ## Run lines carry --heavy; gates never heavy), which §4.2 documents, is built by Task 2.x, not this diff"
+++

## Spec compliance

The live diff of the two declared files is the same as the package diff (compared hunk by hunk). Every decision in the brief is in the diff:

- §3.5 Heavy commands bullet, after Named exclusives (spec:370-382). It matches R2 and R3. It has the brief's text, plus the R2 validation rules (env names are shell variable names, `SPINDLE_*` is reserved, exclusive entries take the `--exclusive` forms, a repo file that sets `[machine.heavy]` is a config error). These rules match the code at internal/config/load.go:333, 340-343, 348 and 371. The deadlock note is correct: a path-form exclusive locks that exact file (spec:345-346).
- The raw `flock` bullet names both flags (spec:391-392). The real refusal text at internal/shellcheck/command.go:22 agrees.
- §5.2 (spec:823-826) matches templates/implementer.md:13 and templates/fixer.md:20 clause by clause. The §10.1 fallback row (spec:1376) still points at §5.2, so the fallback and the templates agree.
- §4.2 key list has `heavy` (spec:662). The R4 sentence, "Absent means not heavy" (R1) and "a bookkeeping plan change (adopted without a plan review)" (R1) are at spec:667-670. The code agrees: internal/plan/diff.go:17, 92 treats a changed `heavy` as bookkeeping. Pre-existing text at spec:128-131 says any plan hash change re-runs plan review. The bookkeeping exception was already in code before this task, and the new §4.2 sentence now states it, so this is not a finding.
- §6 sample (spec:1036-1038) and the user-only list (spec:1071) are present.
- The Go rule is rewritten (spec:1445-1451). It covers builds, tests and lint runs. Its claim that `scripts/check.sh` takes the lock itself is true (scripts/check.sh:7), and check.sh is the whole-project gate (scripts/check.sh:2), which fits "gates are never heavy".
- Skill: leaf and parent keys have `heavy` (SKILL.md:25-26). The heavy rule is the brief's text word for word (SKILL.md:27).

Missing: none from the brief's decision list. The command table gap (spec:88) is outside that list (plan-mandated, minor).
Extra: none. Only the two declared files changed.
Misunderstood: none. One word cut widens a rule (SKILL.md:95, minor).

## Review focus checks

- Skill body word count: I split the body after the second `---\n` on whitespace, the same way as `strings.Fields` at skills/skills_test.go:45-48. Live: 498. HEAD: 500. Limit: 500. The new text contains no `BannedNames` match (internal/testutil/banned.go:7). The controller code check `jmxnukjrr` (task-3.3/code-check) exited 0.
- New spec statements against R1-R5: all match (see above). R2's exact forms ("1-64 characters of [a-z0-9._-], or an absolute path") are covered by the reference to the `--exclusive` forms in §3.5.
- TOML validity: I parsed the §6 sample (spec:943-1052) with Python `tomllib` three ways: as shipped, with the whole `[machine]` block uncommented, and with only the three new lines uncommented. All three parse. The result is `machine.heavy = {env = {GOFLAGS = "-p=1", GOMAXPROCS = "2"}, exclusive = ["/tmp/go-heavy.lock"]}`, and `[[processes.shared]]` stays its own table. The keys match the `toml` tags `heavy` (internal/config/config.go:170) and the `env` / `exclusive` fields of `Heavy` (config.go:175-180).

## Earlier findings, checked as fixed

- F-1: SKILL.md:74 says "touch the same state" again. SKILL.md:78 says "relies on a rule the task's tests cannot see" again, which matches the canonical test (spec:733-734).
- F-2: spec:670 adds "(adopted without a plan review)".
- F-3: spec:375-377 has the R2 validation rules. spec:669 says "Absent means not heavy."
- F-4: spec:1447-1449 says "Go builds, tests and lint runs" and "every Go compile, test or lint run".

## Evidence

1. SKILL.md:95. HEAD:94 read "Do not stop for plan approval." The new text drops "plan". It sits right after "Run `spindle start <plan>` and follow the `spindle` skill.", so its scope can reach past the plan. No code emits an approval step (no match for "approval" in internal/), and no skill names one, so nothing breaks today. But spec:1364 plans "needs approval" network steps for sandboxed harnesses, and those are exactly what this sentence must not cover. The brief allows cuts only "without dropping a rule". This cut widens a rule instead. The body has two spare words, so the fix costs one.
2. spec:88. The command table is the spec's CLI summary. Its `spindle run` row names `--exclusive` and explains its machine-wide lock, but not `--heavy`. The table also leaves out `--step`, so it is not a full flag list. Even so, `--heavy` is the user-facing flag of this feature and takes the same locks, so a reader of the table misses it. Fix: `spindle run [--heavy] [--exclusive <name>]... -- <cmd>`, plus one clause, "`--heavy` applies the machine's `[machine.heavy]` policy (§3.5)".
3. spec:1449. HEAD's rule spelled out the form: "executes as `flock /tmp/go-heavy.lock <cmd>` with `GOFLAGS=-p=1` and `GOMAXPROCS=2`". The new text says "The raw `flock` form stays only for shells outside spindle" but never writes the form. The policy values in the same paragraph are enough to build it, and scripts/check.sh:7 shows it, so this is minor. Fix: "The raw form `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock <cmd>` stays only for shells outside spindle".

## Strengths

- Every new spec statement can be traced to the code or templates it describes: load.go validation, the check-shell message, the implementer and fixer templates, and the plan diff classes.
- The fix round restored the two risk-tag decision tests exactly and saved words with cuts that keep every rule. The only exception is item 1.
- The §6 sample is valid TOML both commented and uncommented, and uses the real config keys.
- The Go rule explains why `scripts/check.sh` must not run with `--heavy`. That is the one deadlock case the §3.5 bullet warns about.

## Assessment

Task quality: good, with minor polish. No critical or important findings. All three minors are one-line text fixes.
