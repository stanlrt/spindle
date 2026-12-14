+++
status = "fail"
friction = [
  "the brief names R1-R5 but gives no run spec path; found it at docs/spindle/2026-12-14-feat-heavy-commands/spec.md through the plan preamble (the implementer could not find it)",
  "other tasks changed the shared working tree (git status) while this review ran",
]

[[finding]]
id = "F-1"
severity = "important"
path = "skills/writing-plans/SKILL.md"
line = 78
summary = "A word cut changed the cross-module-invariant decision test. 'relies on a rule its tests miss' lets 'its' point at the outside code, and 'miss' is weaker than the canonical 'cannot see' (spec:733-734, templates/plan-reviewer.md:38). Line 74 also changes 'the same state' to 'one state'. The brief allows cuts only 'without dropping a rule'."

[[finding]]
id = "F-2"
severity = "minor"
path = "docs/specs/2026-12-13-spindle-design.md"
line = 666
summary = "Plan-mandated. 'a bookkeeping plan change' is not defined anywhere in the design spec, and the sentence leaves out R1's consequence 'adopted without a plan review'. Lines 129-130 say that a changed plan hash re-runs plan review."

[[finding]]
id = "F-3"
severity = "minor"
path = "docs/specs/2026-12-13-spindle-design.md"
line = 370
summary = "Plan-mandated. The Heavy commands bullet leaves out R2's validation rules, which internal/config/load.go:332-348 enforces: env names are variable names, SPINDLE_ names are reserved, and exclusive entries take the --exclusive forms. §4.2 also leaves out R1's 'absent means not heavy'."

[[finding]]
id = "F-4"
severity = "minor"
path = "docs/specs/2026-12-13-spindle-design.md"
line = 1445
summary = "Plan-mandated. The shared-machine Go rule now names only 'Go builds and tests'. The old rule also covered Go lint runs ('Every Go compile, test or lint run'), and that coverage is gone."

[[declined]]
path = "internal/jobs"
reason = "R3 behaviour that the spec now states (the job record keeps heavy and env, spindle jobs shows heavy, env replaces inherited values, job tags win) lives in Task 1.x/2.x code outside this diff"

[[declined]]
path = "internal/graph"
reason = "R4 (code check, parent check and writer ## Run lines carry --heavy; gates never heavy) is built by Task 2.x; this task only documents it"
+++

## Spec compliance

Each brief decision is in the diff:

- §3.5 Heavy commands bullet sits after the Named exclusives bullet (spec:370-379). Its wording matches the brief and R3. The deadlock note is accurate: path-form exclusives lock the exact file (spec:345-346), so a child `flock` on the same file blocks.
- The raw-`flock` bullet names both flags (spec:388-389). This matches the real refusal text at internal/shellcheck/command.go:22.
- §5.2 (spec:820-823) matches templates/implementer.md:13 and templates/fixer.md:20 clause by clause: heavy via `--heavy`; never worker limits, lock files or raw `flock`; serialize other commands with `--exclusive`. The §10.1 fallback row (spec:1373) stays consistent.
- §4.2 key list gains `heavy`, and the R4 sentence is present (spec:658, 664-667). The term in that sentence is F-2.
- §6 sample and the user-only list are present (spec:1033-1035, 1068). The user-only rule matches load.go:371.
- The Go rule is rewritten (spec:1442-1448). Its claim that `scripts/check.sh` takes the lock itself is true (scripts/check.sh:7). F-4 records the dropped lint coverage.
- Skill: leaf and parent keys gain `heavy`, and the heavy rule is verbatim from the brief (SKILL.md:25-27).

Missing: none from the brief's decision list. R1/R2 coverage gaps (F-2, F-3) come from the brief's own wording.
Extra: none.
Misunderstood: the word cuts changed two risk-tag decision tests (F-1). The brief says to cut "without dropping a rule".

## Review focus checks

- Skill body word count: I counted the body after the front matter with `split()`, the same way as `strings.Fields` in skills/skills_test.go:46. Result: 500, which equals the limit (the base a47d0a8 was also 500). The controller's code check `jmxnubdj7` (task-3.3/code-check) exited 0.
- New spec statements against R1-R5: they match, apart from the omissions in F-2 and F-3.
- TOML validity: I uncommented the §6 `[machine]` block through `[[processes.shared]]` and parsed it with Python `tomllib`. It parses to `machine.heavy.env = {GOFLAGS = "-p=1", GOMAXPROCS = "2"}` and `machine.heavy.exclusive = ["/tmp/go-heavy.lock"]`. These keys match the `toml` tags at internal/config/config.go:170-180.

## Evidence

F-1. Canonical test (spec:733-734): "the task must keep a rule that code outside its declared files relies on and that its own tests cannot see." Base skill: "code outside the declared files relies on a rule the task's tests cannot see." New SKILL.md:78: "code outside the declared files relies on a rule its tests miss." The nearest antecedent of "its" is "code outside the declared files", so the test can now read as being about the outside code's tests. "Miss" also turns a structural property ("cannot see") into a coverage gap. Plan writers follow this text, but the plan reviewer judges tags by the canonical text (spec:742), so the writer and the reviewer would disagree about the tag. SKILL.md:74 has the same kind of drift: "touch one state, lock or file" replaces "touch the same state" (spec:724). Fix: restore "a rule the task's tests cannot see" (+2 words) and "the same state" (+1 word), then cut 3 words that carry no rule. One candidate is "Example (four-backtick fence):" → "Example:" (the example's own fence already shows the four backticks). Other cuts are safe: "Do not stop for approval." (SKILL.md:95) agrees with skills/spindle/SKILL.md:40, and "has one `spindle-task` block" (SKILL.md:24) still reads as exactly one.

F-2. spec:664-667 says that "a change of `heavy` alone is a bookkeeping plan change". The design spec has no other use of "bookkeeping". The class exists only in code (internal/plan/diff.go:17, internal/graph/runplan.go:58-60, 159). R1 says such a change is "adopted without a plan review", but a spec reader learns the opposite from spec:129-130. Fix: append "(adopted without a plan review)".

F-3. R2 has these rules: "`env` names are shell variable names; `SPINDLE_*` names are reserved. `exclusive` entries take the `spindle run --exclusive` forms". The code enforces them (load.go:333, 340, 343, 348), but the design spec does not state them. R1 also says "Absent means not heavy". §4.2 does not say it.

F-4. Base text: "Every Go compile, test or lint run executes as `flock /tmp/go-heavy.lock <cmd>`". New text (spec:1445): "Plans mark Go builds and tests `heavy = true`; agents run them with `spindle run --heavy`." No line now tells an agent that an ad hoc Go lint run is heavy.

## Strengths

- §5.2 and the refusal-bullet text match the shipped templates and the check-shell message word for word, so the fallback contract and the hook agree.
- The §6 sample is valid TOML and uses the real config keys.
- The Go rule keeps the opt-in-to-the-same-file point and correctly explains why `scripts/check.sh` must not run with `--heavy`.
- The diff touches only the two declared files.

## Assessment

Task quality: needs fixes. F-1 changes a skill rule that agents follow. F-2 to F-4 are small documentation gaps that come from the brief's wording.
