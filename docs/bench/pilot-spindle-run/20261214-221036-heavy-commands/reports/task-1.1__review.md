+++
status = "pass"

[[declined]]
path = "internal/jobs/jobs.go"
reason = "callers of jobs.ValidExclusive (jobs/jobs.go:163, jobs/command.go:115) sit in unchanged code; the wrapper keeps the signature and the exact behaviour, and the gate ran only -run Exclusive on jobs, so the rest of the jobs suite is not in recorded evidence"

[[declined]]
path = "internal/model/exclusive.go"
reason = "model.ValidExclusive is produced for consumers in later tasks; their use of it is outside this diff"
+++

## Spec compliance

Every decision in the brief is built. I read the review package once. No hunk was cut off, so I read no changed file separately.

- `internal/model/exclusive.go:9-20`: `ValidExclusive` moved unchanged. The regexp `^[a-z0-9][a-z0-9._-]{0,63}$`, the doc comment and the body (an absolute path passes when it is clean and holds no comma; anything else must match the regexp) are identical to the removed lines of `internal/jobs/exclusive.go`. The file imports only the standard library, so the new `jobs -> model` import cannot make a cycle.
- `internal/jobs/exclusive.go:33-36`: `exclusiveName` is deleted. `ValidExclusive` has the exact doc comment `// ValidExclusive is model.ValidExclusive.` and the body `return model.ValidExclusive(arg)`. The `regexp` import is dropped. `strings` and `path/filepath` stay because other code in the file still uses them (the gate build compiles).
- `internal/model/exclusive_test.go:8-19`: the test has every case the brief lists. Valid: `go-heavy`, `a.b_c`, `9x`, `/tmp/go-heavy.lock`, 64 x `a`. Invalid: `""`, `-x`, `A`, `a/b`, `rel/x.lock`, `/tmp/../x`, 65 x `a`, `/tmp/a,b.lock`.
- Missing: none. Extra: none. Misunderstood: none.

Review Focus:
- Comma path: `/tmp/a,b.lock` is in the invalid list (`model/exclusive_test.go:15`). The original jobs test (`jobs/exclusive_test.go:54-68`) did not cover this case. Now `model` covers it.
- Unclean path: `/tmp/../x` is invalid (`model/exclusive_test.go:15`). The relative paths `a/b` and `rel/x.lock` are also invalid.
- 64 and 65 characters: 64 x `a` is valid and 65 x `a` is invalid (`model/exclusive_test.go:9,15`). The `{0,63}` bound is kept unchanged.
- Jobs wrapper: the jobs-side `TestValidExclusive` (`jobs/exclusive_test.go:54`) is unchanged and now exercises the wrapper. The controller gate job `jmxnu7m4z` (step `task-1.1/code-check`, tree `a47d0a8`, the same tree as the review package) exited 0 with `ok internal/model` and `ok internal/jobs`. Its output has no warnings.

## Strengths

- The move is verbatim, so jobs callers see no change in behaviour, and the model function needs no separate proof of equivalence.
- The new test checks real return values for every boundary the brief names. It adds the comma case, which the old suite did not cover.
- The implementer's red run (`undefined: ValidExclusive`, job `jmxnu6r7x` log) shows that the test was written before the code.
- The change stays inside the three files the brief names. `internal/jobs/exclusive_test.go` is kept, which is correct because it is not in the task's file list.

## Assessment

Task quality: ready. No findings. I ran no tests and started no jobs. `spindle jobs` shows no job of this step.
