+++
status = "done"
files_changed = ["internal/shellcheck/command.go", "internal/shellcheck/command_test.go"]
tests = """
$ spindle run --step task-3.2/implement -- sh -c 'GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/shellcheck/'
(before change, job jmxnu8m3q, exit 1)
--- FAIL: TestCheckShellBoundRun/flock_from_another_checkout_is_denied
--- FAIL: TestCheckShellCommand/active_run_refuses_flock
--- FAIL: TestDispatchFactNeverDenies
FAIL	github.com/stanlrt/spindle/internal/shellcheck

(after change, job jmxnu8q94, exit 0)
ok  	github.com/stanlrt/spindle/internal/shellcheck	0.253s
"""
concerns = []
+++

What: the refusal message in internal/shellcheck/command.go now reads "...Use: spindle run --heavy -- <cmd> for a heavy command, or spindle run --exclusive <name> -- <cmd>", as the brief specifies. The matching wantMsg constant in internal/shellcheck/command_test.go was updated first. Allow and deny cases are unchanged.

Test-first: after updating wantMsg and before changing command.go, the scoped package test failed with the old message text in the three expected cases (the bind test, the active-run refusal, and the shell-call half of the never-denies test). After the message change the package passes.

Self-review: the constant is the only producer of this text in the package; gofmt -l reports nothing for the package. No other files were touched. Nothing committed or staged. No jobs of this step remain running (spindle jobs shows both exited). Covering tests: the package ./internal/shellcheck/ is the only one the brief names; other packages were not run.
