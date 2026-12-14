+++
status = "pass-minor"
friction = ["the ledger holds no gate result for task 1.2; the reviewer read the task-1.2/code-check job log (jmxnub31s, exit 0) instead"]

[[finding]]
id = "F-1"
severity = "minor"
path = "internal/config/load.go"
line = 348
summary = "plan-mandated: the exclusive-rule description is a second literal copy of internal/jobs/command.go:116, and it is incomplete against model.ValidExclusive (leading letter or digit, clean path, no comma), so '/run/lock/a,b' is rejected with 'want ... an absolute path'."

[[finding]]
id = "F-2"
severity = "minor"
path = "internal/config/heavy_test.go"
line = 58
summary = "The sorted-order stability case uses two keys in one Load, so a regression to map-order checking passes about half the time; the test does not reliably guard the brief's 'first error is stable' rule."

[[declined]]
path = "internal/jobs/command.go"
reason = "applying Heavy.EnvList and Heavy.Exclusive in spindle run --heavy (and the job variables the SPINDLE_ reservation protects) is task 1.3's work, outside this diff"

[[declined]]
path = "docs/specs/2026-12-13-spindle-design.md"
reason = "user-facing documentation of [machine.heavy] belongs to task 3.3 (design spec and writing-plans skill)"
+++

## Spec compliance

Every decision in the brief is built as written. Nothing is missing, extra or misunderstood.

- `config.Heavy` (internal/config/config.go:175) matches the brief's type and doc comments verbatim. `Machine.Heavy` (config.go:170) carries the mandated doc.
- `Heavy.EnvList` (config.go:185) returns nil for an empty map and `NAME=value` entries sorted by name through `slices.Sorted(maps.Keys(...))`.
- `layerMachine.Heavy` with `toml:"heavy"` is added. `{"machine", "heavy"}` joins the user-only list in `apply`. Load's layer order (load.go:162-189: 0 built-in, 1 user, 2 repo, 3 workspace) confirms that `idx > 1` rejects exactly the repo and workspace files.
- `checkHeavy` (load.go:337) checks env names in sorted order: the regex first, then the `SPINDLE_` reservation. Exclusive entries go through `model.ValidExclusive`. All three messages match the brief character for character. It runs at load.go:416, after the user-only check and before every `[machine]` pick, so a repo file fails on the layer rule first, and a bad user layer returns before any partial write.
- `pick` copies `env` and `exclusive` with the mandated key paths. `defaults.toml` is unchanged.
- New `heavy_test.go` uses `setUser` and `repoWith`. Each Review Focus item has a test: a user file loads with sorted `EnvList`; no policy gives a nil `EnvList` and nil `Exclusive`; repo and workspace files fail with `machine.heavy: user config only`; `"1X"`, `SPINDLE_RUN` and `"rel/x.lock"` fail with their messages.

## Named-risk checks (read-only)

- Adding a map and a slice makes `Machine` non-comparable. A grep across all Go files finds no `==`/`!=` on `Machine` or `Config` and no map keyed by them. The only literal, `config.Machine{MinFreeMB: &mb}` in internal/admit/admit_test.go:169, still compiles.
- Duplicate exclusive entries (`exclusive = ["gpu", "gpu"]`) are accepted by config. They are safe: `takeExclusive` dedups on lock path before it locks (internal/jobs/exclusive.go:201-210), so a heavy job cannot block on its own lock.
- Unknown keys under `[machine.heavy]` are still rejected through `md.Undecoded()` in `applyData` (load.go:309-313).
- The package showed every hunk whole. I read changed files only with grep, to get line numbers. The package has no instruction-file section, so no instruction-file rules apply.

## Evidence

- Test-first: job jmxnuabwa (task-1.2/implement, exit 1) failed to build with `cfg.Machine.Heavy undefined`.
- Implementer: job jmxnuanvb (exit 0) printed `ok github.com/stanlrt/spindle/internal/config 0.136s`.
- Controller code-check: job jmxnub31s (task-1.2/code-check, exit 0) printed the same clean `ok` line, with no warnings.
- The working tree matches the package: `git diff --stat` shows config.go +27 and load.go +31/-1, and heavy_test.go is untracked with 76 lines.

## Findings

### F-1 (minor, plan-mandated): duplicated and incomplete rule description

The exclusive error text exists at internal/config/load.go:348 and again at internal/jobs/command.go:116. Task 1.1 moved the rule itself into `model.ValidExclusive` (internal/model/exclusive.go:15), but the human description of that rule now lives as a literal in two packages. The text also omits three parts of the rule: a name must start with a letter or digit, and a path must be clean and contain no comma. So `exclusive = ["/run/lock/a,b"]` or `["/run/lock/../x"]` is rejected with "want ... or an absolute path" although the value is an absolute path. The brief mandates this text. A shared description next to `ValidExclusive` would remove the copy and could name the missing parts. The CLI has the same gap.

### F-2 (minor): stability test is probabilistic

internal/config/heavy_test.go:58 (`{"b-x", "1A"}`) checks the "first error is stable" rule with one Load of a two-key map. Go randomizes map iteration, so an implementation that dropped the sort would still pass this case about 50% of the time. To guard the rule reliably, the test can run Load several times, or use more invalid names, and require the same first error each time.

## Strengths

- Validation is a separate pure function (`checkHeavy`), called once per layer before any copy, which keeps `apply` linear and prevents partial state.
- It reuses `model.ValidExclusive` instead of copying the rule.
- The tests exercise the real `Load` path through files on disk, not mocks. They cover both rejected layers (repo and workspace), not only the one the Review Focus names.
- The recorded test-first failure followed by a pass shows the tests detect the missing feature.

## Assessment

Task quality: good; ready to proceed. The two minor points can be fixed as polish (F-1 is best done together with the CLI message in task 1.3's files or a model change).
