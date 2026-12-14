# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 1: The machine's heavy policy and `spindle run --heavy`

### Task 1.3: `spindle run --heavy`

Decisions:
- `internal/jobs/jobs.go`: `Job` gains `Heavy bool \`json:"heavy,omitempty"\`` (started with `--heavy`) and `Env []string \`json:"env,omitempty"\`` (the policy's `NAME=value` entries set in the child's environment). New `type StartOptions struct { Exclusive []string; Heavy bool; Env []string }` and `func StartWith(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, o StartOptions) (*Job, error)`: the body of today's `StartExclusive` moves into it, with `names` read from `o.Exclusive`, and the record also sets `Heavy` and `Env`. `StartExclusive` keeps its signature and returns `StartWith(..., StartOptions{Exclusive: names})`.
- In `supervise` (`jobs.go:371`) the child gets the policy env before the tags: `cmd.Env = withExclusive(tagEnv(withEnv(os.Environ(), job.Env), job), ...)` with the same `withExclusive` arguments as today. New `func withEnv(base, set []string) []string`: `base` without every entry whose name (text before the first `=`) is set in `set`, then `set` appended in order. So a policy value replaces an inherited one, and spindle's tags always win.
- `internal/jobs/command.go` `runMain`: new flag `heavy := flags.Bool("heavy", false, "apply the machine's heavy policy ([machine.heavy] in the user config)")`; the usage line becomes `usage: spindle run [--step ID] [--deadline 20m] [--exclusive NAME]... [--heavy] -- CMD [ARG...]`. After `openHere`, when `*heavy` is set: `cfg, _, err := config.Load(repo.Root)`; on error print `spindle run: <err>` and return 1 before any job starts. Append `cfg.Machine.Heavy.Exclusive` to the exclusive names and use `cfg.Machine.Heavy.EnvList()` as the env. Both start calls become `StartWith(dirs[0], run, *step, argv, wd, tree, *deadline, StartOptions{Exclusive: exclusive, Heavy: *heavy, Env: env})`. With no policy set, `--heavy` adds nothing and still records `Heavy`.
- `spindle jobs`: the text command column starts with `heavy ` for a heavy job, before the `excl=` part (`exclusiveText`, `command.go:223`); the JSON row gains `Heavy bool \`json:"heavy,omitempty"\``.
- New `internal/jobs/heavy_test.go` with `//go:build unix`. Use `newRepoHere` (`jobs_test.go:1064`), `withHostDir` (`exclusive_test.go:32`), `cleanupJob` (`jobs_test.go:187`), `waitEnded` (`jobs_test.go:249`); point the user config at a temp dir with `t.Setenv("XDG_CONFIG_HOME", dir)` and write `dir/spindle/config.toml`. The policy lock in these tests is a name under `withHostDir` (for example `heavy-t`), never `/tmp/go-heavy.lock`: the leaf's own test command holds that file through `flock`, so the job would queue until the test times out.
Review Focus: a heavy job's command sees the policy value, not an inherited one (`t.Setenv("GOMAXPROCS", "9")`, policy `"2"`, command `sh -c 'echo "$GOMAXPROCS"'`, log holds `2`); `runMain --heavy` records `Heavy`, the env and the policy's named lock in `Exclusive`; a user config that fails to load exits 1 and starts no job; a job without `--heavy` gets no policy env; `spindle jobs` text shows `heavy`.

```spindle-task
id = "1.3"
files = ["internal/jobs/jobs.go", "internal/jobs/command.go", "internal/jobs/heavy_test.go"]
produces = []
consumes = ["config.Machine.Heavy", "config.Heavy.EnvList"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/"
risk = ["process-control"]
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-1.3/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/'

Copy this line; never type a step id.
