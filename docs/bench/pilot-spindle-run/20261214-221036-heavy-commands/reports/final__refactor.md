+++
status = "fail"
friction = [
  "the package header says the changes are uncommitted, but the work is committed: package head tree a817539 equals the tree of HEAD 96b3750, apart from the untracked .xiper-keep",
  "the input reports reuse the id F-1 for different findings across steps; the echoed ids below carry their source task as a prefix so they stay unique in this report",
]

[[finding]]
severity = "important"
path = "skills/writing-plans/SKILL.md"
line = 95
summary = "A word cut widens an agent rule. Base: 'Do not stop for plan approval.' Now: 'Do not stop for approval.' It follows 'follow the `spindle` skill', whose `kind: human` steps stop for a human decision (skills/spindle/SKILL.md:22, e.g. human/fix-waves: wave, stop or abandon). An agent can read the new sentence as overriding them. Fix: restore 'plan' (+1 word; the body is 498 of 500 words). Judged again from the task-3.3 a2 review (minor there, no id); a wrong or ambiguous skill instruction is important."

[[finding]]
id = "task-1.2-F-1"
severity = "minor"
path = "internal/config/load.go"
line = 348
summary = "Repeated policy literal. The description of the exclusive forms, 'want a name of 1-64 characters of [a-z0-9._-] or an absolute path', is a second copy of the literal at internal/jobs/command.go:118. The rule itself has one home (model.ValidExclusive, internal/model/exclusive.go:15), but its human text now has two. Fix: name the text once next to model.ValidExclusive (a new file on this branch) and use it in both messages, so a later change to the rule changes one place."

[[finding]]
id = "task-1.3-F-1"
severity = "minor"
path = "internal/jobs/command.go"
line = 234
summary = "Naming drift. exclusiveText now also returns `heavy` and `heavy excl=...`, but its name and doc (command.go:234-235) say it returns only `excl=...` or empty. The start-lock comment at command.go:155 still names StartExclusive, but the call below it is now StartWith. Fix: rename the function to match what it shows (for example jobMarks), and update both comments."

[[finding]]
severity = "minor"
path = "internal/jobs/jobs.go"
line = 173
summary = "Inverted doc. StartWith holds the whole start body, but its doc defines it as 'StartExclusive with the machine's heavy policy'. The lock semantics are documented only on the StartExclusive wrapper (jobs.go:163-167), and Job.Exclusive still says 'see StartExclusive' (jobs.go:136-137). jobs knows no policy: it gets a Heavy flag and Env entries. Fix: move the lock text onto StartWith, describe o.Heavy and o.Env as recorded values that set the child env, and point the wrappers at StartWith."

[[finding]]
severity = "minor"
path = "internal/engine/record.go"
line = 261
summary = "Repeated lookup with a misleading name. The Run section calls p.leaf(s.Task) again although writeBrief already holds the result in `task` (record.go:193). It names the result `leaf`, but for a parent fix it is the parent task. Fix: heavy := task != nil && task.Heavy. Judged again from the task-2.3 review (minor, no id)."

[[declined]]
path = "internal/jobs"
reason = "major scope: StartExclusive is now a pass-through whose only production caller is Start, and Start has only test callers; jobs.ValidExclusive is a pure alias of model.ValidExclusive. Folding them into StartWith and model.ValidExclusive removes exported functions."
+++

## Well-shaped

- One exclusive rule, moved and not copied. The regexp and the path check live only in `model.ValidExclusive` (internal/model/exclusive.go:15). Config validation (internal/config/load.go:347) and jobs (internal/jobs/exclusive.go:35) both call it.
- The policy is resolved once, at the CLI edge, and then recorded. `runMain` loads config only under `--heavy` (internal/jobs/command.go:128-136) and fails closed, as the spec requires. It stores the resolved `Exclusive`, `Env` and `Heavy` in the job record. The supervisor reads only the record (internal/jobs/jobs.go:391) and loads no config. This is the right seam: it differs from the fail-open admission hook (internal/admit/admit.go:612-624) for a reason, and a queued job keeps the values it was started with.
- The env order follows from how the calls nest: `withExclusive(tagEnv(withEnv(os.Environ(), job.Env), job), ...)`. Policy values replace inherited ones, and spindle's tags always win, with no special-case code. `withEnv` is a small pure function.
- `plan.Task.Heavy` is one bool. Classify gets it through the existing bookkeeping condition (internal/plan/diff.go:92), with no new branch.
- Every run line comes from one formatter, `graph.RunLine` (internal/graph/rules.go:431). The heavy predicate is one small helper (rules.go:419-425). Gates pass task `""`, so they are never heavy by construction.
- `checkHeavy` is a pure check that runs before any `pick` (load.go:416). It follows the existing `checkWrapped` pattern, so a bad layer leaves no partial state. `config.Heavy` has the same shape as `[machine.heavy]`, and `EnvList` gives a fixed order.
- The instruction text agrees across files: the implementer and fixer templates, design spec §5.2 and the check-shell message name `--heavy` and `--exclusive` the same way.
- Fixed since the earlier review: task-3.3 F-1. SKILL.md:74 reads "touch the same state, lock or file" again, and SKILL.md:78 reads "relies on a rule the task's tests cannot see" again.

## Mechanical checks

- Dead code: none. Every production symbol the branch adds has a non-test consumer:
  - `config.Heavy`, `Machine.Heavy` and `Heavy.EnvList`: internal/jobs/command.go:134-135.
  - `checkHeavy` and `heavyEnvName`: load.go:339 and load.go:416.
  - `model.ValidExclusive`: load.go:347 and jobs/exclusive.go:35.
  - `StartOptions` and `StartWith`: command.go:178 and command.go:182.
  - `withEnv`: jobs.go:391.
  - `Job.Heavy`: command.go:242 and command.go:309.
  - `walker.heavy`: rules.go:415.
  - `Task.Heavy`: diff.go:92, rules.go:424 and record.go:262.
- Duplication: no copy of logic.
  - `withEnv`, `tagEnv` (tag.go:179) and `withExclusive` (exclusive.go:102) all drop entries by name and then append, but each drops a different set of names. A shared helper would also change tag.go, which this branch did not change, and would save about 5 lines. Not flagged.
  - `walker.heavy` and record.go:262 read the same field. After the record.go fix, both are a one-line read of `Task.Heavy`, so a shared helper adds nothing.
- Hardcodes: no existing named constant is restated.
  - The exclusive-forms text repeats an unnamed literal: minor finding task-1.2-F-1.
  - `heavyEnvName` and `shellcheck.assignRe` (internal/shellcheck/shellcheck.go:13) use the same character class, but they mean different things. One checks a config variable name; the other lexes a shell assignment. `assignRe` is also unexported, in a file this branch did not change. Not flagged.
  - `"SPINDLE_"` has a single production use (load.go:342), and no constant exists for it.
  - The test helpers `writeUserConfig` and `repoJobs` (internal/jobs/heavy_test.go) have no existing equivalent. `setUser` is in another package, and the scratch-jobs lookups elsewhere are written inline.

## Evidence

- SKILL.md:95. Base text (diff, old line 94): "Do not stop for plan approval." The spindle skill tells the agent to stop at a human step: "`kind: human`: write a question ..., then `spindle ask` ... When the answer arrives, run the printed `done` line" (skills/spindle/SKILL.md:22). The body has 498 words (split on whitespace, the same way as `strings.Fields` in skills/skills_test.go:46), against the default limit of 500.
- load.go:348 and jobs/command.go:118 hold the same text after their different prefixes. Both tests assert it as a literal (internal/config/heavy_test.go:72 and internal/jobs/exclusive_cmd_test.go:21).
- command.go:234-235: "exclusiveText is `excl=a,^b` ... or \"\" for a job with none". The body at :241-247 adds "heavy ". command.go:155 says "StartExclusive records the supervisor pid", but the calls at :178 and :182 are `StartWith`.
- jobs.go:161: `Start` calls `StartExclusive`. jobs.go:170: `StartExclusive` calls `StartWith`. `git grep` at base 25be198 shows that `runMain` called `StartExclusive` (command.go:166 and :170). At HEAD, the only callers of `Start` are tests (jobs_test.go:108, :156, :719, :1459). The only callers of `jobs.ValidExclusive` are in its own package (command.go:117, exclusive.go:41, jobs.go:181).
- record.go:193 is `task := p.leaf(s.Task)`, and record.go:261 is `leaf := p.leaf(s.Task)`, in the same function. `p.leaf` returns any plan task, parents included.

## Not judged here

- Test-coverage findings from the task reviews are out of this review's lane, because it does not judge test behaviour. These are task-2.1, task-2.2 F-1 and F-2, task-1.2 F-2, task-1.3 F-2 and F-3, and the second task-2.3 item.
- The design-spec completeness items from the task-3.3 a2 review (spec:88 command table, spec:1449 raw `flock` form) are documentation correctness. The final reviewer owns them.

## Refactor verdict

Fix the local items and triage the declined one. The one-word skill fix is the only important item. The other four are doc and naming touch-ups in files this branch changed. The declined item, removing the two exported pass-throughs in `internal/jobs`, goes to the human. I started no jobs; `spindle jobs` shows none running.
