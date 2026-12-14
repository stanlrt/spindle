+++
status = "done"
files_changed = ["internal/config/config.go", "internal/config/load.go", "internal/config/heavy_test.go"]
tests = """
$ spindle run --step task-1.2/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/config/'
ok  	github.com/stanlrt/spindle/internal/config	0.136s
"""
concerns = []
friction = ["the brief's test and Run line wrap the go test in a raw flock; the rails forbid adding flock yourself, so I used the brief's line verbatim"]
+++

What: added `config.Heavy` (Env, Exclusive, `EnvList`) and `Machine.Heavy` in config.go. In load.go: `layerMachine.Heavy`, `{"machine","heavy"}` in the user-only key list, `checkHeavy` (env names by sorted order: regex, then SPINDLE_ reserved; exclusive via `model.ValidExclusive`) called before the `[machine]` picks, and `pick` for env and exclusive. New heavy_test.go covers user-layer load with sorted EnvList, the no-policy default (nil EnvList, nil Exclusive), repo and workspace files rejected with `machine.heavy: user config only`, the three env/exclusive error messages, and first-error stability for env names.

Test-first: before the implementation, the run failed with `internal/config/heavy_test.go:15:19: cfg.Machine.Heavy undefined (type Machine has no field or method Heavy)` and `FAIL ... [build failed]`. After the change the same command passed with `ok github.com/stanlrt/spindle/internal/config 0.136s`.

Self-review: the validation runs after the user-only check, so a repo file fails on the layer rule first. It returns before any `pick`, so no partial write. `gofmt -l internal/config/` is clean. Other modified files in the tree (internal/plan, internal/shellcheck, templates) were already dirty before this task and I did not touch them. Nothing was committed. No jobs of mine remain running.
