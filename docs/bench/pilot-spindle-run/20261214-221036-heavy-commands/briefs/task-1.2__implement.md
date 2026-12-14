# Heavy commands
**Goal:** Plans mark a command `heavy = true` instead of hardcoding the machine's load policy; each machine sets `[machine.heavy]` (env and exclusive locks) in its user config, and `spindle run --heavy` applies it.

## Task 1: The machine's heavy policy and `spindle run --heavy`

### Task 1.2: `[machine.heavy]` in the user config

Decisions:
- `internal/config/config.go`: new type

  ```go
  // Heavy is the machine's load policy for heavy commands: spindle run
  // --heavy applies it. The zero value is no policy.
  type Heavy struct {
  	// Env sets variables in a heavy job's command, replacing inherited values.
  	Env map[string]string `toml:"env"`
  	// Exclusive names the locks a heavy job holds while it runs, in the
  	// forms spindle run --exclusive takes (model.ValidExclusive).
  	Exclusive []string `toml:"exclusive"`
  }
  ```

  and `func (h Heavy) EnvList() []string`: one `NAME=value` entry per `Env` key, sorted by name; nil for an empty map. `Machine` gains the field `Heavy Heavy` with the doc `// Heavy is the load policy for heavy commands. Only the built-in and user layers may set it.`
- `internal/config/load.go`: `layerMachine` gains `Heavy Heavy \`toml:"heavy"\``. Add `{"machine", "heavy"}` to the user-only key list in `apply` (`load.go:347`), so a repo or workspace file that sets it fails with `machine.heavy: user config only`. Then, before the `pick` calls for `[machine]`, validate the layer's values: each `Env` name must match `^[A-Za-z_][A-Za-z0-9_]*$`, else `machine.heavy.env: %q is not a variable name`; a name that starts with `SPINDLE_` fails with `machine.heavy.env: %q: SPINDLE_ variables are reserved`; each `Exclusive` entry must pass `model.ValidExclusive`, else `machine.heavy.exclusive: %q: want a name of 1-64 characters of [a-z0-9._-] or an absolute path`. Check env names in sorted order, so the first error is stable. Copy with `pick(md, &c.Machine.Heavy.Env, l.Machine.Heavy.Env, "machine", "heavy", "env")` and the same for `exclusive`.
- `defaults.toml` does not change: the default is no policy.
- New `internal/config/heavy_test.go`, using `setUser` and `repoWith` from `config_test.go:26,50`.
Review Focus: a user file with env and exclusive loads them, `EnvList` is sorted; no policy gives an empty `EnvList` and nil `Exclusive`; a repo `spindle.toml` with `[machine.heavy]` fails with `machine.heavy: user config only`; `env = { "1X" = "a" }` and `env = { SPINDLE_RUN = "x" }` fail with their messages; `exclusive = ["rel/x.lock"]` fails.

```spindle-task
id = "1.2"
files = ["internal/config/config.go", "internal/config/load.go", "internal/config/heavy_test.go"]
produces = ["config.Heavy", "config.Machine.Heavy", "config.Heavy.EnvList"]
consumes = ["model.ValidExclusive"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/config/"
risk = []
```

## Search

You may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.

## Run

spindle run --step task-1.2/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/config/'

Copy this line; never type a step id.
