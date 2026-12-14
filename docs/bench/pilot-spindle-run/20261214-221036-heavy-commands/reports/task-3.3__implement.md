+++
status = "done-with-concerns"
files_changed = ["docs/specs/2026-12-13-spindle-design.md", "skills/writing-plans/SKILL.md"]
tests = """
$ GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./skills/   (via spindle run --step task-3.3/implement; baseline before edits, job jmxnua1p0)
ok  	github.com/stanlrt/spindle/skills	0.004s

$ same command after edits (job jmxnuaxwe)
ok  	github.com/stanlrt/spindle/skills	0.005s
"""
concerns = [
 "The brief names run spec rules R1-R5 for review; I did not locate that run spec in this worktree, so the new spec statements were checked against the brief's decisions only, not against R1-R5.",
 "The brief's Run line and test command use a raw flock, which the new rule itself forbids for agents. I ran them verbatim as the brief instructs; the controller may want the Run line changed to spindle run --heavy.",
 "git diff also shows uncommitted changes outside this task's files (internal/config/config.go, internal/config/load.go, internal/shellcheck/command.go and its test, templates/fixer.md, templates/implementer.md, templates/templates_test.go) that were not in the start-of-session status. I did not touch them.",
]
friction = [
 "the brief's Run line uses a raw flock, which contradicts the heavy-command rule it documents",
 "the writing-plans body was exactly at the 500-word limit, so the new heavy rule needed word cuts elsewhere",
]
+++

What: added the Heavy commands bullet to spec section 3.5 and reworded the raw-flock refusal bullet to point at `spindle run --heavy`; added `heavy` to the spindle-task key list in 4.2 with the one-paragraph rule; changed the 5.2 implementer contract to match templates/implementer.md; added the commented [machine.heavy] sample and the user-only list entry in section 6; replaced the Go shared-machine rule in section 11 with the [machine.heavy] policy. In skills/writing-plans/SKILL.md added `heavy` to the leaf and parent keys with the `heavy = true` rule and the no-worker-limits/locks/flock rule, and cut words elsewhere (no rule dropped) to stay at 500 words.

Test-first: the skills word-count test was run before any edit and passed (baseline). The edits are documentation, so no new failing test was written; the word-count guard was the check, and it passed at 500 after trimming.

Self-review: the uncommented [machine.heavy] sample parses with a TOML parser (env and exclusive under the machine.heavy table). The new spec statements follow the brief's decisions verbatim; the Go-rule paragraph keeps the opt-in-to-same-file point. No files outside the two listed were edited. No jobs of this step are left running.
