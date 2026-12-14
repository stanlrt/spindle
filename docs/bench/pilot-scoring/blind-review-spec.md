# Spec: machine-level heavy-job slots


Spindle plans today hardcode a machine policy in every test command, for example `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./...`. Move this policy into spindle's user config, so that plans stay portable.

1. **Config:** a new user-config table `[machine.heavy]` with `slots` (integer, default 1) and `cpus` (integer, default: the number of CPUs divided by `slots`, minimum 1). It is valid only in user config (`~/.config/spindle/config.toml`); a repo or workspace config that sets it is an error that names the file and the key, in the same way as `machine.max_writers` today.
2. **Run flag:** `spindle run --heavy [--step <id>] -- <cmd>` waits for one of the `slots` machine-wide slots before the command starts, and frees the slot when the command and every child process end, also when the supervisor is killed. The slot lock files live under spindle's host state folder. The wait is visible in `spindle jobs` as `queued (heavy)`.
3. **Environment:** a heavy job gets `SPINDLE_CPUS=<cpus>` in its environment, and also `GOMAXPROCS=<cpus>` and `GOFLAGS=-p=<cpus>` when they are not set already.
4. **Plans:** a plan task's `test` and `integration_test` keys may start with `heavy: ` (for example `test = "heavy: go test ./internal/graph/"`). Spindle strips the prefix and runs that command with `--heavy`. `spindle plan check` accepts the prefix.
5. **Doctor:** `spindle doctor` prints the effective `slots` and `cpus` and where they came from.
6. **Docs:** the README machine section and `skills/writing-plans/SKILL.md` describe the `heavy:` prefix instead of the flock form. Skill files must stay within their word limits (`go test ./skills/`).

