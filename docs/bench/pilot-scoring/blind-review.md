# Blind review output (verbatim)

Reviewer: fresh Claude Code session, `--model claude-opus-5-5`, tools Read/Grep/Glob only, cwd holding only spec.md and X/Y/Z.diff. Run 2026-12-14T23:14:15Z to 23:20:13Z, cost $3.09. Counts were recorded before the mapping was opened.

Mapping (revealed after counting): X = A (Neon), Y = C (Spindle), Z = B (Minimal).

## X
- [critical] internal/jobs/command.go:144 — `--heavy` never waits for one of N machine-wide slots. There is no slot lock under the host state folder; it only adds any `exclusive` locks the user has configured. With the default config, heavy jobs run with no limit and `spindle jobs` never shows `queued (heavy)`.
- [important] internal/config/config.go:159 — `[machine.heavy]` has no `slots` key (default 1) and no `cpus` key (default CPU count divided by `slots`, minimum 1). It takes `exclusive` and `env` instead, so a user config that follows the spec, such as `slots = 2`, fails to load with "unknown key".
- [important] internal/jobs/jobs.go:404 — There is no `SPINDLE_CPUS`, and `GOMAXPROCS`/`GOFLAGS=-p=` are not derived from `cpus`. The policy's `env` replaces inherited values instead of being set only when unset. Because the `SPINDLE_` prefix is reserved, a user cannot even set `SPINDLE_CPUS` by hand.
- [important] internal/plan/parse.go:53 — The `heavy: ` prefix on `test`/`integration_test` is not recognised; a separate `heavy = true` key is used instead. `test = "heavy: go test ./..."` passes `plan check` unchanged and then runs literally as `heavy: go test ...`, which fails in the shell.
- [important] internal/config/load.go:497 — `spindle doctor` is not extended to print the effective `slots`/`cpus` and where they came from. Doctor is untouched, and nothing records which layer set the heavy keys.
- [minor] skills/writing-plans/SKILL.md:25 — The skill teaches a `heavy = true` key instead of the `heavy:` prefix, and the README machine section is not updated.
- [minor] internal/jobs/jobs.go:482 — `lookPathIn` resolves empty or `.` PATH entries against the supervisor's working directory and returns an absolute path. This bypasses Go's `exec.ErrDot` protection and ignores `job.Dir`.
Counts: critical=1 important=4 minor=2

## Y
- [critical] internal/jobs/command.go:129 — `--heavy` never waits for one of N machine-wide slots. There is no slot lock under the host state folder; it only adds the policy's `exclusive` locks. With the default (empty) policy, heavy jobs run with no limit and `spindle jobs` never shows `queued (heavy)`.
- [important] internal/config/config.go:175 — `[machine.heavy]` has no `slots` key (default 1) and no `cpus` key (default CPU count divided by `slots`, minimum 1). It takes `env` and `exclusive` instead, so a user config that follows the spec, such as `slots = 2`, is rejected as an unknown key.
- [important] internal/jobs/jobs.go:392 — There is no `SPINDLE_CPUS`, and `GOMAXPROCS`/`GOFLAGS=-p=` are not derived from `cpus`. `withEnv` replaces inherited values instead of setting them only when unset, and `SPINDLE_*` names are rejected by the config.
- [important] internal/plan/parse.go:53 — The `heavy: ` prefix is not supported; a `heavy = true` key is used instead. `test = "heavy: go test ./..."` is accepted by `plan check` but runs literally as `heavy: go test ...` without `--heavy`, and fails.
- [important] internal/config/load.go:419 — `spindle doctor` does not print the effective `slots`/`cpus` or their source. Doctor is untouched, and the heavy keys are not recorded with `ld.mark`.
- [minor] skills/writing-plans/SKILL.md:27 — The skill documents a `heavy = true` key instead of the `heavy:` prefix, and the README machine section is not updated.
- [minor] internal/jobs/heavy_test.go:96 — `TestRunWithoutHeavyGetsNoPolicyEnv` indexes `js[0]` without checking the length, so it panics instead of failing. It also ignores the `ReadFile` error at line 102.
Counts: critical=1 important=4 minor=2

## Z
- [critical] internal/jobs/command.go:128 — `--heavy` never waits for one of N machine-wide slots. There is no slot lock under the host state folder; `applyHeavy` only adds the policy's `exclusive` locks. With no policy, heavy jobs run with no limit and `spindle jobs` never shows `queued (heavy)`.
- [important] internal/config/config.go:178 — `[machine.heavy]` has no `slots` key (default 1) and no `cpus` key (default CPU count divided by `slots`, minimum 1). It takes `env` and `exclusive` instead, so a user config that follows the spec, such as `slots = 2`, fails to load.
- [important] internal/jobs/jobs.go:399 — There is no `SPINDLE_CPUS`, and `GOMAXPROCS`/`GOFLAGS=-p=` are not derived from `cpus`. `overlayEnv` replaces the caller's values instead of setting them only when unset, and `SPINDLE_*` names are refused.
- [important] internal/plan/parse.go:53 — The `heavy: ` prefix is not supported; a `heavy = true` key is used instead. `test = "heavy: go test ./..."` passes `plan check` and runs literally as `heavy: go test ...` without `--heavy`, and fails.
- [important] internal/config/load.go:430 — `spindle doctor` does not print the effective `slots`/`cpus` or where they came from. Doctor is untouched, and nothing records which layer set `machine.heavy`.
- [minor] skills/writing-plans/SKILL.md:27 — The skill documents a `heavy = true` key instead of the `heavy:` prefix, and the README machine section is not updated.
- [minor] internal/config/load.go:291 — `checkHeavy` only rejects blank `exclusive` entries. Invalid lock names (for example `Go Heavy` or relative paths) load cleanly and only fail later at `spindle run --heavy`.
- [minor] skills/writing-plans/SKILL.md:91 — To stay under the word limit, it drops the existing "Never split as much as possible" rule.
Counts: critical=1 important=4 minor=3