+++
status = "pass-minor"

[[finding]]
id = "F-1"
severity = "minor"
path = "internal/jobs/command.go"
line = 234
summary = "The exclusiveText doc comment is out of date. It says the function returns `excl=...` or \"\", but it now also returns `heavy` and `heavy excl=...`. The start-lock comment at command.go:155 still names StartExclusive as the call."

[[finding]]
id = "F-2"
severity = "minor"
path = "internal/jobs/heavy_test.go"
summary = "Coverage gaps: no test that `--heavy` with no [machine.heavy] policy still records Heavy and adds no env or locks (a brief statement), no test of the `heavy` field in `spindle jobs --json`, and no test that a bad user config leaves a run without --heavy working."

[[finding]]
id = "F-3"
severity = "minor"
path = "internal/jobs/heavy_test.go"
line = 96
summary = "Test robustness: TestRunWithoutHeavyGetsNoPolicyEnv reads js[0] without checking the length (an index panic would abort the package run), and it drops the os.ReadFile error at :102. TestRunHeavyBadConfigStartsNoJob (:115) checks only the `spindle run: ` prefix, which every exit-1 path prints."

[[declined]]
path = "internal/config"
reason = "The policy's own validation (env names, reserved SPINDLE_ prefix, exclusive name forms) and EnvList ordering are tasks 1.1 and 1.2. This diff only consumes them. I read checkHeavy (load.go:337) and EnvList (config.go:185) only to rule out a tag override through withEnv."
+++

## Spec compliance

I read the review package once and read no changed file separately, because no hunk was cut off. The package lists no instruction files, and `git ls-files` shows no AGENTS.md, CLAUDE.md or similar in the repo.

- `Job` has `Heavy bool json:"heavy,omitempty"` and `Env []string json:"env,omitempty"` (jobs.go, Job struct). Built.
- `StartOptions{Exclusive, Heavy, Env}` and `StartWith(...)` exist. The old StartExclusive body moved into StartWith, which reads `names` from `o.Exclusive` and records `Heavy` and `Env`. `StartExclusive` keeps its signature and delegates (jobs.go:169-170). Built.
- `supervise` sets `cmd.Env = withExclusive(tagEnv(withEnv(os.Environ(), job.Env), job), <same args as before>)` (jobs.go:391). Built as specified.
- `withEnv(base, set)` drops each base entry whose name appears in `set`, then appends `set` in order (jobs.go:983). Built. Because tagEnv and withExclusive run after it, spindle's tags always win. Config also rejects `SPINDLE_` names (load.go:343).
- `runMain` has the `--heavy` flag with the exact help text and usage line. After `openHere`, it loads config only when `*heavy` is set (command.go:129). On a load error it prints `spindle run: <err>` and returns 1 before any lock or job. It appends the policy's exclusive names, takes `EnvList()` as the env, and both start calls use `StartWith(... StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})`. Built.
- With no policy, `env` stays nil and no names are appended, but `Heavy` is still recorded. The code does this; no test covers it (F-2).
- `spindle jobs` text output prefixes the command with `heavy ` before the `excl=` part (command.go:243). The JSON row has `Heavy bool json:"heavy,omitempty"` in the right position. Built.
- `heavy_test.go` has `//go:build unix`. It uses `newRepoHere`, `withHostDir`, `cleanupJob` and `waitEnded`, and points `XDG_CONFIG_HOME` at a temp dir. The policy lock is `heavy-t` under `withHostDir`, never `/tmp/go-heavy.lock`. Built as specified.
- Review focus items:
  - The heavy job sees the policy value: GOMAXPROCS inherited as 9, policy 2, log holds `2` (TestRunHeavyAppliesPolicy). Covered.
  - The record holds Heavy, Env `[GOMAXPROCS=2]` and Exclusive `[heavy-t]`. Covered.
  - A bad user config exits 1 and starts no job. Covered.
  - A job without `--heavy` gets no policy env (log `9`, empty Heavy, Env and Exclusive). Covered.
  - The jobs text shows `heavy excl=heavy-t`. Covered.
- Extra: none. Misunderstood: none.

## Strengths

- `withEnv` is a small pure function with a direct unit test (TestWithEnv). Its order (policy over inherited, tags over policy) matches the brief.
- StartWith still deduplicates the merged names (`slices.Compact(slices.Sorted(...))`), so `--exclusive heavy-t --heavy` with policy `heavy-t` takes the lock once. A nested `--heavy` job inside a heavy parent inherits the lock through the existing SPINDLE_EXCLUSIVE path and does not lock it again.
- The config load runs before the `--step` start lock, so an error path never holds `.start.lock`.
- Scope mode is safe. `buildChild` (scope_linux.go:60) returns a `systemd-run --scope` command, and `cmd.Env` is set on it. Scope mode runs the command as a child of systemd-run with that environment, so both the plain and scope paths get the policy env.
- `createRecord` has only the one caller in StartWith (jobs.go:196), so no other start path can drop `Heavy` or `Env`.
- The tests check real behaviour (child output in the log, the persisted record, CLI text), not mocks.

## Evidence

- F-1:
  - command.go:234-235 says exclusiveText "is `excl=a,^b` ... or \"\" for a job with none". After this change, a heavy job with no names returns `heavy`, and one with names returns `heavy excl=...`. The name and the comment no longer describe what the function returns.
  - command.go:155 says "StartExclusive records the supervisor pid before it returns", but the call below it is now StartWith. The behaviour is the same because StartWith holds the moved body. Only the comment is wrong.
- F-2:
  - The brief says "With no policy set, `--heavy` adds nothing and still records `Heavy`". No test runs `--heavy` with an empty user config.
  - No test reads `spindle jobs --json` for the new `heavy` field.
  - No test runs a plain `spindle run` with a broken user config. That run should still succeed, because config loads only under `--heavy`.
  - The code is correct for all three cases. They are only untested.
- F-3:
  - heavy_test.go:96-98 reads `js[0]` without the `len(js) != 1` check that TestRunHeavyAppliesPolicy has at :54. A regression that starts no job would panic and stop the whole package run.
  - heavy_test.go:102 discards the ReadFile error.
  - heavy_test.go:115 checks only the `spindle run: ` prefix. Every exit-1 path in runMain prints that prefix, so the test does not show that the config load caused the failure.
- Test evidence: I did not re-run the tests. The implementer's job `jmxnufpom` (task-1.3/implement) and the controller gate `jmxnuh6ii` (task-1.3/code-check) both ran `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/` and exited 0. Both logs hold only `ok  github.com/stanlrt/spindle/internal/jobs` (48.3 s and 49.0 s), with no warnings.
- The log assertion `!strings.Contains(log, "9")` in TestRunHeavyAppliesPolicy is not flaky. takeExclusive writes to the job log only on failure (exclusive.go:193), and Admit is nil on this path, so buildChild writes no scope line.

## Assessment

Task quality: good. All brief requirements are built as specified. The three findings are documentation and test hygiene only. I started no jobs.
