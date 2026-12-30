# vm-executor Implementation Plan

> **For agentic workers:** spindle itself drives this plan (roadmap user
> decision 2): the controller runs `spindle next` / `spindle done` on a
> binary pinned to `main`, with the fork's templates as a stopgap until the
> R1 skills land. Implementers never commit; the controller commits after
> review. Steps use checkbox (`- [ ]`) syntax for tracking.

```spindle-run
type = "feat"
slug = "vm-executor"
```

**Goal:** Writer steps can run on a remote host through a user-supplied
executor helper (spec §7.1). With `[executor] kind = "remote"`, the engine
emits `task-<id>/implement` and `task-<id>/fix-<n>` as command steps whose
job is `spindle executor drive <step>`. The driver calls the helper as its
own child process (acquire, run, status, fetch), writes `patch.diff` and
`report.md` into the step's handoff directory, and `spindle done` applies
the patch to the shared tree. Handles live in the task's item state and are
released after commit, task drop, a failed or stopped driver, `spindle
stop` and run end, outside the engine lock, with throttled retries on later
passes (also for finished runs). A helper's exit 75 re-queues the driver
job through the existing admission queue.
`spindle executor test <helper>` checks a helper against the protocol. A
reference helper, `spindle-exec-ssh` (a pool of SSH hosts), ships as a
sample under `examples/`, with tests that use a fake `ssh`.

**Spec:** `docs/specs/2026-12-13-spindle-design.md` §7, §7.1 (the
protocol), §6 (`[executor]`), §3.5 (jobs, sweep, process identity), §3.9
(idle watcher), §4.6 (fix rounds), §10.1 (headless run). Seams plan
`docs/plans/2026-12-14-seams.md` "Collisions" (VM-executor bullet). Roadmap
`docs/plans/2026-12-14-roadmap-to-ready.md` user decisions 1–2. Read the
sections a task names before you start it.

**Base:** `main` after claude-code-min and seams both merge. This plan
builds on names those PRs add (listed under "Open readings", reading 1).
Task 4 edits `internal/config/load.go` after seams Task 8 rewrote it: never
run it before seams is on `main`.

**Architecture:**

- New packages: `internal/helperproto` (leaf; the calling convention
  shared with merge gates, §8.1; the forges PR reuses it),
  `internal/handoff` (leaf; the local side of the §7 handoff contract),
  `internal/executor` (protocol client, handle bookkeeping, stop hook;
  the engine imports it, it never imports `engine`),
  `internal/executor/drive` (driver, conformance, `spindle executor`;
  only `cmd/spindle` imports it), `internal/executor/executortest` (a
  fake helper with a synchronous `run`).
- Every writer of state outside a pass (driver, stop hook, release) takes
  the engine lock first (`Store.EngineLock`), because a pass saves the
  whole state at its end.
- The graph stays pure: the engine reads driver jobs and handoff files
  into `Input.Drivers`.
- No second supervisor and no new step kind: the driver is an ordinary
  `spindle run` job, its record has kind `agent` with `Remote = true`, and
  the emitted step has kind `command`.

**Tech stack:** Go 1.27, stdlib plus `github.com/BurntSushi/toml` (already
required). No new dependency. The reference helper uses only the stdlib
and the `ssh`, `scp`, `git`, `setsid` and `timeout` programs.

**Plan style:** exact signatures, real test code, values and behaviour. You
write the bodies.

## Global constraints

Every task's requirements include this section.

- Repo: `/home/stan/Repos/System/spindle` (absolute path; `cd` there in each
  command). Branch: the PR branch the controller creates from `main`.
- Start every shell command with `export PATH=/home/stan/.local/go/bin:$PATH`.
- **Go load rule:** run every go command as
  `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go <cmd>`, scoped to the
  packages your task changes. Never `go test ./...`. Slow commands run in
  the background. `bash scripts/check.sh` takes that lock itself: never
  wrap it in another flock. Only the controller runs `check.sh`, after every
  batch, on a scratch worktree of HEAD, and keeps it green.
- Implementers do not build or test `./cmd/spindle/`. The controller runs
  `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./cmd/spindle/`
  after every batch.
- Commands: a command's logic lives in its package; `cmd/spindle/cmd_<name>.go`
  holds only one `func init()`.
- Workspace paths come from `internal/workspace` or `internal/state`.
- No git writes (`add`, `commit`, `stash`, `checkout`, `reset`) on the repo.
  Tests create their own temp repos. Write only the files your task lists;
  need another file: stop and report.
- **Tests never touch a real remote host.** No test opens a network
  connection. Helpers under test are the fake helper (Task 7) or the
  reference helper with a fake `ssh` and `scp` on its configured paths.
- **Process tests** follow `.superpowers/sdd/framing.md`: `TestMain` marks
  fds 3..255 close-on-exec before it spawns anything; sleeps last at most
  30 s; every spawned or deliberately detached process writes its pid to a
  file, and `t.Cleanup` kills it by recorded pid plus start token
  (`jobs.ProcStart`); `TestMain` fails the run when a recorded process is
  still alive after `m.Run`. After running tests, list the `/proc/*/fd`
  holders of `/tmp/go-heavy.lock` and `ps` for `sleep`, `__supervise` and
  `*.test`; leave nothing behind.
- Processes: long commands in the background; stop only a process you
  started, by its recorded pid; never `pkill`, `killall` or a pattern kill;
  no watchers, dev servers or gopls left running.
- Git tests call `testutil.GitEnv(t)` (global config and identity) and
  also `t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")`, which `GitEnv` does
  not set. Config tests
  never read the real `~/.config/spindle` (temp `HOME` and
  `XDG_CONFIG_HOME`).
- Every `switch` over an enum from `internal/model` covers every value
  (`exhaustive` runs in CI).
- Errors: wrapped (`fmt.Errorf("...: %w", err)`); config errors keep the
  loader's `<file>: <key>: <problem>` form.
- **No vendor names in Go code.** Harness and model names appear only in
  `defaults.toml`, in `internal/harness` and its adapter packages, and in
  tests. Shipped docs (`docs/executor-helpers.md`, the example README) name
  no cloud, product or stack.
- **Behaviour stays the same with default config** (`kind = "shared"`).
  Engine goldens (`internal/engine/testdata/golden/`) and stall fixtures
  (`internal/engine/testdata/stalls/`) stay byte-identical; do not
  regenerate them.
- Shipped text: present tense, ASD-STE100 style.

## Protocol constants (reference for every task)

| Name | Value | Owner |
|---|---|---|
| `executor.Version` / `executor.VersionEnv` | `1` / `SPINDLE_EXECUTOR_VERSION` | Task 7 |
| `helperproto.ExitUnsupported` / `ExitNoCapacity` | `3` / `75` | Task 3 |
| `helperproto.MaxReply` | `1 << 20` bytes | Task 3 |
| Verb timeouts (unexported `executor.timeout`) | acquire 10 min (2 min for a release-acquire, Task 9); run, status, fetch, release 60 s | Task 7 |
| `executor.EnvBrief` / `executor.EnvReport` | `SPINDLE_BRIEF` / `SPINDLE_REPORT`: the remote paths of the brief and of the report the agent writes; the helper sets both in the run's environment | Task 7 |
| Driver exit codes (`drive.Exit*`) | `0` handoff ready; `1` infrastructure failure; `2` usage; `3` stop (the run needs the human) | Task 10 |
| Poll interval (`drive.PollEvery`) | 15 s, one stdout line per poll | Task 10 |
| Handoff files (`handoff.*`) | `patch.diff`, `report.md`, `base`, `brief.md`, `base.bundle`, `stop.txt` | Task 8 |
| Release retry throttle | at most one try per handle per 5 min, except at run end and in `spindle stop` | Task 9 |
| Handoff directory | `<run dir>/handoff/<state.FileName(step, attempt)>/` (`Store.HandoffDir`) | Task 6 |
| Scratch ref | `refs/spindle/<run id>/task-<id>` (`handoff.ScratchRef`); deleted at run end | Task 8 |
| Acquire key | `<run id>/<task id>/<n>`, `n` = the task's handles that are retired or lost (`executor.NextKey`); recorded in item state before `acquire` | Task 9 |

The engine's reaction to each driver exit is in Task 12 (`remoteRunning`).

## Collisions

- **seams Task 8 (`internal/config/load.go`, `config.go`, `harness.go`,
  `defaults.toml`).** Task 4 here adds its own file
  `internal/config/executor.go`, one `layer` field, one apply call per
  layer, one finalize check, and the `HeadlessRun` capability field. It
  starts from seams' committed version. Do not run it before seams merges.
- **claude-code-min.** Task 10 imports `templates.Get`
  (`github.com/stanlrt/spindle/templates`) and inlines the template into the
  remote brief; the remote host needs spindle only for `spindle version`
  and `spindle run`. Task 2 extends `jobs.RunBounded`
  (`internal/jobs/bounded_*.go`), which claude-code-min adds. Task 13 edits
  `internal/engine/record.go` and `engine.go`, which claude-code-min Task 23
  and seams Tasks 14–15 also changed: start from `main`.
- **The spec file.** No edit. Readings that the spec leaves open are listed
  under "Open readings" and documented in `docs/executor-helpers.md`.
- **Within this plan.** Same-package order: Tasks 7, 9, then 11
  (`internal/executor`); Tasks 10, 11 (`internal/executor/drive`).
  `plan-batches` places them in different batches. Tasks 2 and 16 share
  the package `internal/jobs` but no file; `plan-batches` puts both in
  batch 1. Run them in separate worktrees, or start Task 16 after Task 2's
  files compile.
- **Follow-up for claude-code-min (do not edit here).** The R1 controller
  skill `skills/spindle/SKILL.md` (owned by the claude-code-min branch)
  needs one line: "a ready command step with no `run:` line means: run its
  `done:` line".

## Batches

Computed by the fork's `plan-batches` on the deps declaration below.

| Batch | Tasks | Checkpoint |
|---|---|---|
| 1 | 1, 2, 4, 5, 6, 8, 16 | `check.sh` |
| 2 | 3, 12 | `check.sh` |
| 3 | 7 | `check.sh` |
| 4 | 9 | `check.sh` |
| 5 | 10, 13 | `check.sh` and `go build ./cmd/spindle/` |
| 6 | 11 | `check.sh` and `go build ./cmd/spindle/` |
| 7 | 14, 15 | `check.sh` |

Run at most 3 implementers at once; start strong-tier tasks first (2, 16,
12, 13). Tasks in `internal/{engine,graph,jobs}/**` start on the strong tier
(the repo's path override, roadmap decision 4).

Deps declaration (`.superpowers/sdd/deps.txt`):

```
task: 1
files: internal/version/version.go internal/version/version_test.go cmd/spindle/cmd_version.go

task: 2
files: internal/jobs/bounded_unix.go internal/jobs/bounded_other.go internal/jobs/bounded_test.go internal/jobs/command.go internal/jobs/stophook_test.go

task: 3
files: internal/helperproto/helperproto.go internal/helperproto/helperproto_test.go
needs: 2 consumes=jobs.RunBoundedWith jobs.BoundedOpts

task: 4
files: internal/config/executor.go internal/config/executor_test.go internal/config/config.go internal/config/harness.go internal/config/load.go internal/config/defaults.toml

task: 5
files: internal/harness/headless.go internal/harness/headless_test.go internal/harness/claudecode/headless.go internal/harness/claudecode/headless_test.go

task: 6
files: internal/state/state.go internal/state/lock.go internal/state/exec_test.go

task: 7
files: internal/executor/protocol.go internal/executor/protocol_test.go internal/executor/executortest/fake.go
needs: 3 consumes=helperproto.Call helperproto.Spec helperproto.UnsupportedError helperproto.CapacityError helperproto.FailureError
needs: 1 consumes=version.String

task: 8
files: internal/handoff/handoff.go internal/handoff/handoff_test.go

task: 9
files: internal/executor/handles.go internal/executor/handles_test.go
needs: 6 consumes=state.ExecHandle ItemState.Handles Store.EngineLock state.RunIDs
needs: 7 consumes=executor.Helper executortest.MaybeRun

task: 10
files: internal/executor/drive/drive.go internal/executor/drive/brief.go internal/executor/drive/drive_test.go
needs: 4 consumes=config.Executor Config.Executor
needs: 5 consumes=harness.HeadlessArgv harness.HeadlessRequest
needs: 7 consumes=executor.Helper executor.AcquireRequest executor.RunRequest executortest.MaybeRun
needs: 8 consumes=handoff.PrepareBase handoff.ScratchRef handoff.Patch
needs: 9 consumes=executor.Current executor.NextKey executor.Record executor.Update
needs: 6 consumes=Store.HandoffDir StepRecord.Remote
needs: 16 consumes=jobs.Requeue jobs.Admitted

task: 11
files: internal/executor/drive/conformance.go internal/executor/drive/command.go internal/executor/drive/conformance_test.go internal/executor/install.go internal/executor/install_test.go cmd/spindle/cmd_executor.go
needs: 2 consumes=jobs.OnStopped
needs: 8 consumes=handoff.PrepareBase
needs: 9 consumes=executor.Retire executor.Release
needs: 10 consumes=drive.Drive drive.Deps drive.ExitStop

task: 12
files: internal/graph/graph.go internal/graph/rules.go internal/graph/remote.go internal/graph/remote_test.go
needs: 4 consumes=Config.Executor config.ExecutorRemote
needs: 6 consumes=StepRecord.Remote

task: 13
files: internal/engine/engine.go internal/engine/record.go internal/engine/output.go internal/engine/remote.go internal/engine/remote_test.go internal/engine/engine_test.go
needs: 6 consumes=Store.HandoffDir StepRecord.Remote Store.EngineLock state.EngineLockTimeout
needs: 7 consumes=executortest.MaybeRun
needs: 8 consumes=handoff.Integrate handoff.DeleteRefs
needs: 9 consumes=executor.Retire executor.Release executor.ReleaseWorkspace executor.Current executor.Record
needs: 12 consumes=graph.DriverFact Input.Drivers

task: 14
files: examples/spindle-exec-ssh/main.go examples/spindle-exec-ssh/pool.go examples/spindle-exec-ssh/remote.go examples/spindle-exec-ssh/main_test.go examples/spindle-exec-ssh/README.md
needs: 11 consumes=drive.Conformance drive.Violation

task: 15
files: docs/executor-helpers.md README.md
needs: 11 consumes=drive.Conformance check names

task: 16
files: internal/jobs/jobs.go internal/jobs/requeue_test.go
```

---

## Task 1: `internal/version` and `spindle version`

Spec §7.1 ("the same spindle version as the driver"). Tier: fast.

```spindle-task
id = "1"
files = ["internal/version/version.go", "internal/version/version_test.go", "cmd/spindle/cmd_version.go"]
produces = ["version.Version", "version.String", "version.VersionCommand"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/version/"
risk = []
```

**Interfaces:**

```go
// Package version reports the version of this spindle binary.
package version

// Version is set at link time (-ldflags "-X github.com/stanlrt/spindle/internal/version.Version=v1.2.3").
var Version = ""

// String returns Version when set; else the module version from the build
// info when it is not "(devel)"; else "devel+<first 12 hex of vcs.revision>"
// with "-dirty" when vcs.modified is "true"; else "devel".
func String() string

// VersionCommand is `spindle version`: it prints String() and a newline.
// Any argument prints "usage: spindle version" to stderr and exits 2.
func VersionCommand() cli.Command
```

`cmd/spindle/cmd_version.go`:
`func init() { cli.Register(version.VersionCommand()) }`.

- [ ] **Step 1: Write the failing test** `internal/version/version_test.go`:

```go
package version

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestStringPrefersLinkTimeVersion(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = "v9.9.9"
	if got := String(); got != "v9.9.9" {
		t.Fatalf("String() = %q", got)
	}
}

func TestStringFallsBackToBuildInfo(t *testing.T) {
	old := Version
	t.Cleanup(func() { Version = old })
	Version = ""
	got := String()
	if got == "" || !(strings.HasPrefix(got, "devel") || strings.HasPrefix(got, "v")) {
		t.Fatalf("String() = %q", got)
	}
	if String() != got {
		t.Fatal("String() is not stable")
	}
}

func TestVersionCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := VersionCommand().Run(context.Background(), nil, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if strings.TrimSpace(out.String()) != String() {
		t.Fatalf("printed %q", out.String())
	}
	if code := VersionCommand().Run(context.Background(), []string{"x"}, &out, &errb); code != 2 {
		t.Fatalf("extra argument: exit %d", code)
	}
}
```

- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 2: Bounded runs with stderr and a stdout cap; the stop hook

Spec §7.1 (calling convention: stderr goes to the job log, reply at most
1 MB; `spindle stop` calls `release` from its own process), §3.5. Tier:
strong (jobs path; process control).

```spindle-task
id = "2"
files = ["internal/jobs/bounded_unix.go", "internal/jobs/bounded_other.go", "internal/jobs/bounded_test.go", "internal/jobs/command.go", "internal/jobs/stophook_test.go"]
produces = ["jobs.RunBoundedWith", "jobs.BoundedOpts", "jobs.OnStopped"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Bounded|StopHook' ./internal/jobs/"
risk = ["process-control"]
```

**Interfaces:**

```go
// BoundedOpts are the options of RunBoundedWith.
type BoundedOpts struct {
	// Stderr receives the command's stderr as it arrives; nil discards it.
	Stderr io.Writer
	// MaxStdout caps the stdout bytes kept; 0 means no cap. Bytes past the
	// cap are read and dropped, so the command never blocks on a full pipe.
	MaxStdout int64
}

// RunBoundedWith is RunBounded with options. A non-zero exit returns the
// *exec.ExitError from Wait (callers read ExitCode()); a timeout or a
// cancelled ctx returns the timeout error, after the group is stopped.
func RunBoundedWith(ctx context.Context, argv, env []string, stdin []byte, timeout time.Duration, o BoundedOpts) ([]byte, error)

// OnStopped, when non-nil, is called by `spindle stop` with the record of
// each job that it stopped (Stop returned nil and the job was alive), in
// the stop command's own process, after the stop. A panic in it is
// recovered and printed to stderr. Nil by default.
var OnStopped func(j Job)
```

Decisions:
- `RunBounded` becomes `return RunBoundedWith(ctx, argv, env, stdin, timeout, BoundedOpts{})`.
  Its behaviour and its tests stay as they are. `bounded_other.go` gets the
  same refusing `RunBoundedWith`.
- The kill path does not change: SIGTERM to the recorded group, SIGKILL
  after `boundedGrace`, only while the leader's start token matches.
- Stderr is copied through a writer that the timeout path stops waiting
  for after `boundedGrace` (set `cmd.WaitDelay` as today), so a background
  grandchild that holds stderr cannot hang the call.
- `OnStopped`: call it in `stopMain` after a successful `Stop` of an alive
  job, and in `stopStep` for each job it stopped. Never call it from
  `Stop` itself: the engine calls `Stop` while it holds the engine lock,
  and the hook takes that lock.

- [ ] **Step 1: Write the failing tests.** Append to
  `internal/jobs/bounded_test.go` (unix build tag, as the file has):

```go
func TestBoundedWithStderrAndExitCode(t *testing.T) {
	var errb bytes.Buffer
	out, err := RunBoundedWith(context.Background(),
		[]string{"sh", "-c", `cat; echo oops >&2; exit 3`}, nil, []byte(`{"a":1}`),
		10*time.Second, BoundedOpts{Stderr: &errb})
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Fatalf("err = %v", err)
	}
	if string(out) != `{"a":1}` || strings.TrimSpace(errb.String()) != "oops" {
		t.Fatalf("out %q stderr %q", out, errb.String())
	}
}

func TestBoundedWithCapsStdout(t *testing.T) {
	out, err := RunBoundedWith(context.Background(),
		[]string{"sh", "-c", `head -c 3000000 /dev/zero`}, nil, nil,
		20*time.Second, BoundedOpts{MaxStdout: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1024 {
		t.Fatalf("kept %d bytes", len(out))
	}
}
```

  `internal/jobs/stophook_test.go`:

```go
package jobs

import (
	"bytes"
	"testing"
)

func TestStopHookRecoversPanic(t *testing.T) {
	old := OnStopped
	t.Cleanup(func() { OnStopped = old })
	OnStopped = func(Job) { panic("boom") }
	var errb bytes.Buffer
	callStopped(Job{ID: "j1"}, &errb) // must not panic
	if !bytes.Contains(errb.Bytes(), []byte("boom")) {
		t.Fatalf("stderr %q", errb.String())
	}
}
```

  `callStopped(j Job, stderr io.Writer)` is the unexported helper that
  `stopMain` and `stopStep` call; it does nothing when `OnStopped` is nil.
  Also add one test that runs `stopMain` on a real tracked job (reuse the
  file's existing job helpers and `t.Cleanup` kills) and asserts the hook
  received that job's id once.
- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command, then the whole package once:
  `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/`
  — expect PASS. Check for leftovers as the framing says.
- [ ] **Step 5:** Write your report.

## Task 3: `internal/helperproto`: the shared calling convention

Spec §7.1 "Calling convention" (shared with merge gates, §8.1). Tier: mid.

```spindle-task
id = "3"
files = ["internal/helperproto/helperproto.go", "internal/helperproto/helperproto_test.go"]
produces = ["helperproto.Call", "helperproto.Spec", "helperproto.UnsupportedError", "helperproto.CapacityError", "helperproto.FailureError", "helperproto.MaxReply", "helperproto.ExitUnsupported", "helperproto.ExitNoCapacity"]
consumes = ["jobs.RunBoundedWith", "jobs.BoundedOpts"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/helperproto/"
risk = ["process-control", "parsing-semantics"]
```

**Interfaces:**

```go
// Package helperproto runs one call of a versioned JSON helper: an executor
// helper (spec 7.1) or a merge gate (spec 8.1).
package helperproto

const (
	MaxReply        = 1 << 20
	ExitUnsupported = 3
	ExitNoCapacity  = 75
)

// Spec is one helper call.
type Spec struct {
	Argv       []string      // the helper command and its verb
	VersionEnv string        // name of the protocol version variable
	Version    int           // its value
	Env        []string      // more KEY=VALUE entries for the helper
	Timeout    time.Duration // the verb's bound
	Stderr     io.Writer     // receives the helper's stderr; may be nil
}

// UnsupportedError: the helper exited 3. Line is its last non-empty stderr line.
type UnsupportedError struct{ Line string }

// CapacityError: the helper exited 75. Message is error.message from its
// stdout, or "no capacity" when stdout has none.
type CapacityError struct{ Message string }

// FailureError: any other failure. Code is the exit code, or -1 for a
// timeout, a start failure or a reply that does not parse. Message is
// error.message from stdout when the helper wrote one, else a description.
type FailureError struct {
	Code    int
	Message string
	Err     error
}

// Call writes req as one JSON object to the helper's stdin and closes it,
// and on exit 0 decodes stdout into reply. Unknown reply keys are ignored.
// Stdout must hold exactly one JSON object of at most MaxReply bytes.
func Call(ctx context.Context, s Spec, req, reply any) error
```

Each error type has an `Error() string`: `helper does not support protocol
version <n>: <line>`, `helper has no capacity: <message>`, `helper failed
(exit <code>): <message>`.

Decisions:
- `Call` runs `jobs.RunBoundedWith(ctx, s.Argv, append(s.Env,
  fmt.Sprintf("%s=%d", s.VersionEnv, s.Version)), stdin, s.Timeout,
  jobs.BoundedOpts{Stderr: w, MaxStdout: MaxReply + 1})`, where `w` copies
  to `s.Stderr` and keeps the last non-empty line.
- Stdout longer than `MaxReply` is a `FailureError` with message
  `reply exceeds 1 MB`. A reply with trailing non-space text after the
  object, or that is not an object, is a `FailureError` with message
  `reply does not parse: <json error>`.
- On a non-zero exit, stdout `{"error": {"message": "..."}}` gives the
  message; a stdout that does not parse leaves the generic message.
- `exec.ErrWaitDelay` (exit 0, but a grandchild still held stdout past
  `boundedGrace`): decode the reply when it parses, else return a
  `FailureError` with Code -1 and message
  `helper left a process holding stdout`.

- [ ] **Step 1: Write the failing test** `internal/helperproto/helperproto_test.go`
  (fake helpers are `sh -c` scripts; every one exits within 1 s):

```go
package helperproto

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
)

func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()
	os.Exit(m.Run())
}

func spec(script string, stderr *bytes.Buffer) Spec {
	return Spec{Argv: []string{"sh", "-c", script, "helper"}, VersionEnv: "SPINDLE_EXECUTOR_VERSION",
		Version: 1, Timeout: 5 * time.Second, Stderr: stderr}
}

func TestCallRoundTrip(t *testing.T) {
	var reply struct {
		Handle string `json:"handle"`
	}
	s := spec(`read -r line; [ "$SPINDLE_EXECUTOR_VERSION" = 1 ] || exit 9
		case "$line" in *'"key":"k"'*) echo '{"handle":"h1","extra":true}';; *) exit 8;; esac`, nil)
	if err := Call(context.Background(), s, map[string]string{"key": "k"}, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Handle != "h1" {
		t.Fatalf("reply %+v", reply)
	}
}

func TestCallExitCodes(t *testing.T) {
	var errb bytes.Buffer
	err := Call(context.Background(), spec(`echo 'supports: 2' >&2; exit 3`, &errb), struct{}{}, &struct{}{})
	var ue *UnsupportedError
	if !errors.As(err, &ue) || ue.Line != "supports: 2" || !strings.Contains(errb.String(), "supports: 2") {
		t.Fatalf("exit 3: %v (stderr %q)", err, errb.String())
	}
	err = Call(context.Background(), spec(`echo '{"error":{"message":"pool full"}}'; exit 75`, nil), struct{}{}, &struct{}{})
	var ce *CapacityError
	if !errors.As(err, &ce) || ce.Message != "pool full" {
		t.Fatalf("exit 75: %v", err)
	}
	err = Call(context.Background(), spec(`echo '{"error":{"message":"disk"}}'; exit 1`, nil), struct{}{}, &struct{}{})
	var fe *FailureError
	if !errors.As(err, &fe) || fe.Code != 1 || fe.Message != "disk" {
		t.Fatalf("exit 1: %v", err)
	}
}

func TestCallRejectsBadReplies(t *testing.T) {
	for name, script := range map[string]string{
		"not json":  `echo nope`,
		"two":       `echo '{}{}'`,
		"array":     `echo '[]'`,
		"too large": `head -c 1100000 /dev/zero | tr '\0' ' '; echo '{}'`,
	} {
		err := Call(context.Background(), spec(script, nil), struct{}{}, &struct{}{})
		var fe *FailureError
		if !errors.As(err, &fe) || fe.Code != -1 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCallTimeout(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	s := spec(`echo $$ > `+pidFile+`; exec sleep 20`, nil)
	s.Timeout = 300 * time.Millisecond
	t.Cleanup(func() { // framing: kill by recorded pid and start token
		b, _ := os.ReadFile(pidFile)
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 {
			if start := jobs.ProcStart(pid); start != "" && jobs.PIDAlive(pid, start) {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	start := time.Now()
	err := Call(context.Background(), s, struct{}{}, &struct{}{})
	var fe *FailureError
	if !errors.As(err, &fe) || fe.Code != -1 || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout: %v after %s", err, time.Since(start))
	}
}
```

- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS; check for leftover `sleep`.
- [ ] **Step 5:** Write your report.

## Task 4: Config `[executor]` and the headless-run capability

Spec §6 (`[executor]`; `pass_env` from the user file only), §10.1
(headless run). Tier: mid.

```spindle-task
id = "4"
files = ["internal/config/executor.go", "internal/config/executor_test.go", "internal/config/config.go", "internal/config/harness.go", "internal/config/load.go", "internal/config/defaults.toml"]
produces = ["config.Executor", "Config.Executor", "config.ExecutorShared", "config.ExecutorWorktree", "config.ExecutorRemote", "HarnessCaps.HeadlessRun"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/config/"
risk = ["parsing-semantics"]
```

**Interfaces:**

```go
// executor.go
const (
	ExecutorShared   = "shared"
	ExecutorWorktree = "worktree"
	ExecutorRemote   = "remote"
)

// Executor is the [executor] table (spec 7, 7.1).
type Executor struct {
	Kind        string   `toml:"kind"`
	Helper      string   `toml:"helper"`
	PassEnv     []string `toml:"pass_env"`
	MaxParallel int      `toml:"max_parallel"`
}

// executorLayer is one file's [executor] table; nil fields were not set.
type executorLayer struct {
	Kind        *string   `toml:"kind"`
	Helper      *string   `toml:"helper"`
	PassEnv     *[]string `toml:"pass_env"`
	MaxParallel *int      `toml:"max_parallel"`
}

// applyExecutor checks one layer's table and applies the keys it set.
// userLayer is true for the built-in layer and the user file.
func applyExecutor(c *Config, l *executorLayer, userLayer bool) error

// checkExecutor runs at finalize, after Capabilities is resolved.
func checkExecutor(c *Config) error

// config.go: Config gains
	Executor Executor

// HarnessCaps gains
	HeadlessRun bool // toml key headless_run
```

Decisions:
- `layer` gains `Executor *executorLayer \`toml:"executor"\``; the loader
  calls `applyExecutor` for each layer in order and `checkExecutor` once in
  finalize. The capability decoding (seams Task 8) gains the key
  `headless_run`, applied like the other capability keys.
- `defaults.toml`: add `headless_run = true` under
  `[harnesses.claude-code.capabilities]` and the block
  `[executor]` / `kind = "shared"` with the commented `helper`, `pass_env`
  and `max_parallel` lines of spec §6.
- Layer errors (each wrapped by the loader's file prefix):
  - `executor.kind must be shared, worktree or remote, got %q`
  - `executor.helper must be an absolute path, got %q` (an empty string
    is allowed: it unsets the helper)
  - `executor.pass_env: user config only` (a repo layer set it)
  - `executor.pass_env: %q is not a variable name` (not
    `^[A-Za-z_][A-Za-z0-9_]*$`)
  - `executor.pass_env: %q: spindle sets SPINDLE_ variables itself`
  - `executor.max_parallel must be >= 0, got %d`
- Finalize errors (name the file that last set `executor.kind`):
  - kind `worktree`: `executor.kind "worktree" is not available in this version; use shared or remote`
  - kind `remote` with an empty helper: `executor.kind = "remote" needs executor.helper`
  - kind `remote` and `!Capabilities.HeadlessRun`:
    `executor.kind = "remote": harness %q has no headless run, so the remote executor is unavailable`
  - kind `remote` and `deadlines.agent_minutes = 0`:
    `executor.kind = "remote" needs deadlines.agent_minutes > 0` (the
    driver job's deadline and the remote deadline come from it; Tasks 10
    and 12 read the config value and hardcode no fallback)
- `PassEnv` is a list: a later user layer replaces it (lists replace, seams
  layering rule). `Kind` "" never reaches readers: the built-in layer sets
  `shared`.

- [ ] **Step 1: Write the failing test** `internal/config/executor_test.go`
  (it uses the existing helpers `setUser(t, content) string` and
  `repoWith(t, content) string`):

```go
package config

import (
	"strings"
	"testing"
)

func TestExecutorDefaults(t *testing.T) {
	setUser(t, "")
	cfg, _, err := Load(repoWith(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Executor.Kind != ExecutorShared || cfg.Executor.Helper != "" || cfg.Executor.MaxParallel != 0 {
		t.Fatalf("executor = %+v", cfg.Executor)
	}
	if !cfg.Capabilities.HeadlessRun {
		t.Fatal("the built-in harness declares headless_run")
	}
}

func TestExecutorRemoteFromUserAndRepo(t *testing.T) {
	setUser(t, "[executor]\npass_env = [\"CLOUD_TOKEN\"]\n")
	cfg, _, err := Load(repoWith(t, "[executor]\nkind = \"remote\"\nhelper = \"/opt/h\"\nmax_parallel = 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := Executor{Kind: ExecutorRemote, Helper: "/opt/h", PassEnv: []string{"CLOUD_TOKEN"}, MaxParallel: 2}
	if cfg.Executor.Kind != want.Kind || cfg.Executor.Helper != want.Helper ||
		strings.Join(cfg.Executor.PassEnv, ",") != "CLOUD_TOKEN" || cfg.Executor.MaxParallel != 2 {
		t.Fatalf("executor = %+v", cfg.Executor)
	}
}

func TestExecutorErrors(t *testing.T) {
	cases := []struct{ name, user, repo, want string }{
		{"bad kind", "", "[executor]\nkind = \"vm\"\n", `executor.kind must be shared, worktree or remote, got "vm"`},
		{"relative helper", "", "[executor]\nhelper = \"bin/h\"\n", `executor.helper must be an absolute path, got "bin/h"`},
		{"repo pass_env", "", "[executor]\npass_env = [\"A\"]\n", "executor.pass_env: user config only"},
		{"bad name", "[executor]\npass_env = [\"A-B\"]\n", "", `executor.pass_env: "A-B" is not a variable name`},
		{"spindle var", "[executor]\npass_env = [\"SPINDLE_RUN\"]\n", "", `executor.pass_env: "SPINDLE_RUN": spindle sets SPINDLE_ variables itself`},
		{"negative", "", "[executor]\nmax_parallel = -1\n", "executor.max_parallel must be >= 0, got -1"},
		{"worktree", "", "[executor]\nkind = \"worktree\"\n", `executor.kind "worktree" is not available in this version`},
		{"no helper", "", "[executor]\nkind = \"remote\"\n", `executor.kind = "remote" needs executor.helper`},
		{"no headless", "[harnesses.claude-code.capabilities]\nheadless_run = false\n",
			"[executor]\nkind = \"remote\"\nhelper = \"/opt/h\"\n", "has no headless run"},
		{"no agent deadline", "", "[deadlines]\nagent_minutes = 0\n[executor]\nkind = \"remote\"\nhelper = \"/opt/h\"\n",
			"needs deadlines.agent_minutes > 0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setUser(t, c.user)
			_, _, err := Load(repoWith(t, c.repo))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}
```

- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS (the whole config package,
  including `models.golden`, which must not change).
- [ ] **Step 5:** Write your report.

## Task 5: Headless-run argv from the harness adapter

Spec §10.1 (headless run: the adapter builds the argv), §7.1 (`argv`).
Seams plan "Collisions" (the VM PR must build the Claude Code headless
argv). Tier: fast.

```spindle-task
id = "5"
files = ["internal/harness/headless.go", "internal/harness/headless_test.go", "internal/harness/claudecode/headless.go", "internal/harness/claudecode/headless_test.go"]
produces = ["harness.HeadlessRequest", "harness.HeadlessArgv", "claudecode.HeadlessArgv"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/harness/..."
risk = []
```

**Interfaces:**

```go
// internal/harness/headless.go
// HeadlessRequest is one non-interactive harness run.
type HeadlessRequest struct {
	Model, Effort, Prompt string
}

// HeadlessArgv returns the argv of a headless run on the named harness,
// built by its adapter. A harness with no adapter for it is an error:
// `harness %q has no headless run adapter`.
func HeadlessArgv(name string, r HeadlessRequest) ([]string, error)

// internal/harness/claudecode/headless.go
// HeadlessArgv is the argv of a non-interactive run: print mode, the model
// and effort when set, no permission prompts (the remote host is the
// sandbox), and the prompt as the last word.
func HeadlessArgv(model, effort, prompt string) []string
```

Decisions:
- Claude Code argv, from `claude --help` on this machine (2026-12-13):
  `["claude", "--print", "--model", model, "--effort", effort,
  "--permission-mode", "bypassPermissions", prompt]`. Omit the `--model`
  pair when `model` is empty and the `--effort` pair when `effort` is
  empty. Comment that the CI smoke test confirms the flags (spec §10.2).
- `claudecode` takes plain strings, not `harness.HeadlessRequest`:
  `harness` imports `claudecode` (seams Task 7), so the reverse import is
  a cycle.
- `harness.HeadlessArgv` uses a map from harness name to an adapter
  function; only `"claude-code"` has an entry.

- [ ] **Step 1: Write the failing tests.**

```go
// internal/harness/claudecode/headless_test.go
package claudecode

import (
	"slices"
	"testing"
)

func TestHeadlessArgv(t *testing.T) {
	got := HeadlessArgv("opus", "high", "do it")
	want := []string{"claude", "--print", "--model", "opus", "--effort", "high",
		"--permission-mode", "bypassPermissions", "do it"}
	if !slices.Equal(got, want) {
		t.Fatalf("argv = %q", got)
	}
	got = HeadlessArgv("", "", "p")
	if !slices.Equal(got, []string{"claude", "--print", "--permission-mode", "bypassPermissions", "p"}) {
		t.Fatalf("argv without model and effort = %q", got)
	}
}
```

```go
// internal/harness/headless_test.go
package harness

import (
	"slices"
	"strings"
	"testing"
)

func TestHeadlessArgvRegistry(t *testing.T) {
	got, err := HeadlessArgv("claude-code", HeadlessRequest{Model: "haiku", Prompt: "p"})
	if err != nil || got[0] != "claude" || !slices.Contains(got, "haiku") || got[len(got)-1] != "p" {
		t.Fatalf("claude-code: %q %v", got, err)
	}
	if _, err := HeadlessArgv("other", HeadlessRequest{}); err == nil ||
		!strings.Contains(err.Error(), `harness "other" has no headless run adapter`) {
		t.Fatalf("unknown harness: %v", err)
	}
}
```

- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 6: State: handles, the remote flag, the handoff directory, the engine lock

Spec §7.1 (handles in item state, kept across fix rounds), §3.2. Tier: fast.

```spindle-task
id = "6"
files = ["internal/state/state.go", "internal/state/lock.go", "internal/state/exec_test.go"]
produces = ["state.ExecHandle", "ItemState.Handles", "StepRecord.Remote", "Store.HandoffDir", "state.EngineLockFile", "state.EngineLockTimeout", "Store.EngineLock", "state.RunIDs"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/state/"
risk = []
```

**Interfaces:**

```go
// ExecHandle is one remote executor handle of a task (spec 7.1).
type ExecHandle struct {
	Key      string    `json:"key"`    // <run>/<task>/<n>; recorded before acquire
	Handle   string    `json:"handle"` // opaque, from the helper; empty until acquire replies
	Helper   string    `json:"helper"` // the helper path that acquired it; release uses it
	Base     string    `json:"base,omitempty"` // base commit of the latest run call
	Acquired time.Time `json:"acquired"`
	// Job is the SPINDLE_JOB of the driver job that last recorded the
	// handle or called run on it; empty outside a spindle job.
	Job string `json:"job,omitempty"`
	// Retired: the handle must not be used again; its release is due.
	Retired bool `json:"retired,omitempty"`
	// Lost: status replied lost. A lost handle is also retired.
	Lost bool `json:"lost,omitempty"`
	// Released: the helper confirmed the release (exit 0).
	Released bool `json:"released,omitempty"`
	// ReleaseErr is the error of the last failed release; ReleaseTried is
	// when it ran. They throttle retries and ledger notes (Task 9).
	ReleaseErr   string    `json:"release_err,omitempty"`
	ReleaseTried time.Time `json:"release_tried,omitzero"`
}

// ItemState gains
	// Handles lists the task's executor handles in acquire order.
	Handles []ExecHandle `json:"handles,omitempty"`

// StepRecord gains
	// Remote marks a writer record whose work runs through the executor
	// helper (its emitted step is a command step; its kind stays agent).
	Remote bool `json:"remote,omitempty"`

// EngineLockFile is the name of the engine lock in the run directory.
const EngineLockFile = "engine.lock"

// EngineLockTimeout is how long a taker of the engine lock waits (the
// engine's value today; the state-file lock keeps its own 10 s).
const EngineLockTimeout = 10 * time.Minute

// EngineLock takes the engine lock of the run. Writers of state outside a
// pass take it before Update.
func (s *Store) EngineLock() (unlock func(), err error)

// RunIDs lists the run ids under the workspace's runs directory, sorted.
// A missing directory gives none.
func RunIDs(repoRoot string) ([]string, error)

// HandoffDir is handoff/<FileName(step, attempt)> under the run directory.
// It creates nothing.
func (s *Store) HandoffDir(step string, attempt int) string
```

Decisions:
- The new fields are `omitempty`: a state file without them reads as
  before, and `state.Schema` (claude-code-min) does not change.
- `EngineLock` uses `flock.Lock(filepath.Join(s.Dir, EngineLockFile),
  EngineLockTimeout)`. Do not use `lock.go`'s `lockTimeout`: it is 10 s,
  for the state file. Task 13 switches the engine (engine lock and
  `start.lock`) to `EngineLockTimeout` and deletes its own constant.

- [ ] **Step 1: Write the failing test** `internal/state/exec_test.go`:

```go
package state

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandoffDir(t *testing.T) {
	s := Open(t.TempDir(), "r1")
	got := s.HandoffDir("task-3/fix-1", 2)
	if got != filepath.Join(s.Dir, "handoff", "task-3__fix-1__a2") {
		t.Fatalf("HandoffDir = %s", got)
	}
}

func TestExecFieldsOmittedWhenEmpty(t *testing.T) {
	b, _ := json.Marshal(ItemState{})
	if strings.Contains(string(b), "handles") {
		t.Fatalf("empty item state: %s", b)
	}
	b, _ = json.Marshal(StepRecord{})
	if strings.Contains(string(b), "remote") {
		t.Fatalf("empty record: %s", b)
	}
}

func TestRunIDs(t *testing.T) {
	root := t.TempDir()
	if ids, err := RunIDs(root); err != nil || len(ids) != 0 {
		t.Fatalf("no workspace: %v %v", ids, err)
	}
	for _, id := range []string{"b", "a"} {
		if _, err := CreateRun(root, &RunState{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if ids, _ := RunIDs(root); strings.Join(ids, ",") != "a,b" {
		t.Fatalf("RunIDs = %v", ids)
	}
}
```
- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 7: Executor protocol types, the typed client, and the fake helper

Spec §7.1 (verbs table, idempotency, exit codes). Tier: mid.

```spindle-task
id = "7"
files = ["internal/executor/protocol.go", "internal/executor/protocol_test.go", "internal/executor/executortest/fake.go"]
produces = ["executor.Version", "executor.VersionEnv", "executor.Helper", "executor.AcquireRequest", "executor.AcquireReply", "executor.Base", "executor.RunRequest", "executor.StatusReply", "executor.FetchReply", "executor.EnvBrief", "executor.EnvReport", "executortest.MaybeRun", "executortest.EnvDir", "executortest.EnvMode", "executortest.Calls"]
consumes = ["helperproto.Call", "helperproto.Spec", "helperproto.UnsupportedError", "helperproto.CapacityError", "helperproto.FailureError", "version.String"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/executor/..."
risk = ["process-control", "parsing-semantics"]
```

**Interfaces:**

```go
// Package executor holds the remote executor protocol (spec 7.1) and the
// bookkeeping of executor handles in run state.
package executor

const (
	Version    = 1
	VersionEnv = "SPINDLE_EXECUTOR_VERSION"
	EnvBrief   = "SPINDLE_BRIEF"
	EnvReport  = "SPINDLE_REPORT"

	VerbAcquire = "acquire"
	VerbRun     = "run"
	VerbStatus  = "status"
	VerbFetch   = "fetch"
	VerbRelease = "release"

	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
	StateLost    = "lost"
)

// timeout bounds each verb: acquire 10 min, the others 60 s (unexported).
func timeout(verb string) time.Duration

type AcquireRequest struct {
	Key  string `json:"key"`
	Run  string `json:"run"`
	Task string `json:"task"`
}
type AcquireReply struct {
	Handle  string `json:"handle"`
	Spindle string `json:"spindle"`
}
type Base struct {
	SHA    string `json:"sha"`
	Bundle string `json:"bundle"`
}
type RunRequest struct {
	Handle   string            `json:"handle"`
	Base     Base              `json:"base"`
	Brief    string            `json:"brief"`
	Argv     []string          `json:"argv"`
	Env      map[string]string `json:"env"`
	Deadline string            `json:"deadline"` // RFC 3339 UTC
}
type HandleRequest struct {
	Handle string `json:"handle"`
}
type StatusReply struct {
	State string `json:"state"`
	Exit  *int   `json:"exit,omitempty"`
}
type FetchRequest struct {
	Handle string `json:"handle"`
	Dest   string `json:"dest"`
}
type FetchReply struct {
	Base string `json:"base"`
}

// Helper calls one executor helper. Stderr receives the helper's stderr
// (the job log, through the driver's own stderr). Env adds KEY=VALUE
// entries; tests use it for the fake helper's settings.
type Helper struct {
	Path   string
	Stderr io.Writer
	Env    []string
}

// Call runs `<Path> <verb>` through helperproto.Call with Version and the
// verb's timeout. It returns the helperproto error types unchanged.
func (h Helper) Call(ctx context.Context, verb string, req, reply any) error

// acquireWithin is Acquire with its own bound (Task 9's release-acquire
// uses 2 min). Unexported.
func (h Helper) acquireWithin(ctx context.Context, r AcquireRequest, bound time.Duration) (AcquireReply, error)

// Typed calls. Each checks the reply and returns a *helperproto.FailureError
// with Code -1 when the reply breaks the protocol: acquire needs a non-empty
// handle and spindle; status needs a known state and an exit for done and
// failed; fetch needs a 40-hex base.
func (h Helper) Acquire(ctx context.Context, r AcquireRequest) (AcquireReply, error)
func (h Helper) Run(ctx context.Context, r RunRequest) error
func (h Helper) Status(ctx context.Context, handle string) (StatusReply, error)
func (h Helper) Fetch(ctx context.Context, handle, dest string) (FetchReply, error)
func (h Helper) Release(ctx context.Context, handle string) error
```

```go
// Package executortest is a fake executor helper for tests. A test binary
// whose TestMain calls MaybeRun becomes the helper when EnvDir is set.
package executortest

const (
	EnvDir  = "SPINDLE_FAKE_HELPER_DIR"  // the fake's state directory
	EnvMode = "SPINDLE_FAKE_HELPER_MODE" // comma-separated faults, see below
)

// MaybeRun runs the fake helper and exits when EnvDir is set and
// os.Args[1] is one of the five verbs. Otherwise it returns at once, so a
// test binary re-executed as a job supervisor (which inherits EnvDir from
// t.Setenv) still runs as the supervisor.
func MaybeRun()

// Calls returns the verbs the fake received in dir, in order (it appends
// one line per call to dir/calls.log).
func Calls(dir string) []string
```

Fake helper behaviour (state in `EnvDir`; a handle is 16 hex chars from
`sha256(key)` so a repeated key gets the same handle):
- `SPINDLE_EXECUTOR_VERSION` other than `1`: one stderr line
  `fake helper: supported protocol versions: 1`, exit 3.
- `acquire`: writes `<dir>/<handle>/key`, replies
  `{"handle": h, "spindle": version.String()}`.
- `run`: refuses an unknown handle (exit 1 with an error object). When
  `<dir>/<handle>/state` says `running`, it is a no-op. Else it removes
  `<dir>/<handle>/work`, runs `git init -q work`, then
  `git -C work fetch -q <bundle> 'refs/*:refs/spindle-base/*'` and
  `git -C work checkout -q <sha>`, copies the brief to
  `<dir>/<handle>/brief.md`, and runs `argv` **synchronously** in `work`
  with `os.Environ()` plus `env` plus `SPINDLE_BRIEF=<dir>/<handle>/brief.md`
  and `SPINDLE_REPORT=<dir>/<handle>/report.md`, under a 50 s context. It
  records the exit in `<dir>/<handle>/exit` and `state` = `done` (exit 0)
  or `failed`, and stores the base sha.
- `status`: unknown handle: `lost`; else the recorded state and exit.
- `fetch`: in `work`, `git add -A` then `git diff --binary --cached <sha>`
  into `dest/patch.diff`; copies `report.md` to `dest/report.md` when it
  exists; replies the stored base.
- `release`: removes `<dir>/<handle>`; an unknown handle exits 0.
- Faults (`EnvMode`): `capacity-once` (the first acquire exits 75 with
  `{"error":{"message":"pool full"}}`), `unsupported` (every call exits 3
  with the same stderr line as a version mismatch:
  `fake helper: supported protocol versions: 1`),
  `new-handle` (acquire ignores the key), `slow` (status replies `running`
  for the first 2 calls per handle), `bad-base` (fetch replies 40 zeros),
  `fail-release` (release exits 1), `lost` (status always replies `lost`),
  `no-exit3` (ignores the version variable), `old-spindle` (acquire
  replies spindle `v0.0.0-other`).

- [ ] **Step 1: Write the failing test** `internal/executor/protocol_test.go`:

```go
package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor/executortest"
	"github.com/stanlrt/spindle/internal/helperproto"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/testutil"
)

// TestMain serves three roles: the fake helper (MaybeRun, only when
// os.Args[1] is a verb), the job supervisor of jobs that Task 9's and
// Task 11's tests start, and the survivor check of the framing.
func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()
	executortest.MaybeRun()
	if os.Getenv("SPINDLE_TEST_SUPERVISE") == "1" {
		n := len(os.Args)
		os.Unsetenv("SPINDLE_TEST_SUPERVISE")
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		code := jobs.Supervise(ctx, os.Args[n-2], os.Args[n-1])
		stop()
		os.Exit(code)
	}
	jobs.SupervisorCommand = func(jobsDir, id string) (*exec.Cmd, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^$", "--", jobsDir, id)
		cmd.Env = append(os.Environ(), "SPINDLE_TEST_SUPERVISE=1")
		return cmd, nil
	}
	code := m.Run()
	if left := survivors(); len(left) > 0 {
		fmt.Fprintf(os.Stderr, "executor tests left processes behind: %s\n", strings.Join(left, ", "))
		code = 1
	}
	os.Exit(code)
}

var tracked struct {
	sync.Mutex
	jobs [][2]string // jobs dir, id
}

// startTracked starts a job and records it for the survivor check.
func startTracked(jobsDir, run, step string, argv []string, dir string, d time.Duration) (*jobs.Job, error) {
	j, err := jobs.Start(jobsDir, run, step, argv, dir, "", d)
	if err == nil {
		tracked.Lock()
		tracked.jobs = append(tracked.jobs, [2]string{jobsDir, j.ID})
		tracked.Unlock()
	}
	return j, err
}

// survivors kills, by recorded pid and start token, every tracked job
// process still alive, and names them.
func survivors() []string {
	tracked.Lock()
	defer tracked.Unlock()
	var left []string
	for _, tj := range tracked.jobs {
		rec, err := jobs.Get(tj[0], tj[1])
		if err != nil {
			continue
		}
		for _, p := range [][2]any{{rec.PID, rec.ChildStart}, {rec.SupervisorPID, rec.SupervisorStart}} {
			pid, start := p[0].(int), p[1].(string)
			if pid > 0 && jobs.PIDAlive(pid, start) {
				left = append(left, fmt.Sprintf("job %s pid %d", rec.ID, pid))
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
	return left
}

// fake returns a Helper that runs this test binary as the fake helper.
func fake(t *testing.T, mode string) (Helper, string) {
	t.Helper()
	dir := t.TempDir()
	return Helper{Path: os.Args[0], Stderr: &bytes.Buffer{},
		Env: []string{executortest.EnvDir + "=" + dir, executortest.EnvMode + "=" + mode}}, dir
}

// baseRepo makes a repo with one commit and a bundle of it.
func baseRepo(t *testing.T) (sha, bundle string) {
	t.Helper()
	testutil.GitEnv(t)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644)
	testutil.RunGit(t, dir, "add", "-A")
	testutil.RunGit(t, dir, "commit", "-q", "-m", "init")
	sha = testutil.RunGit(t, dir, "rev-parse", "HEAD")
	testutil.RunGit(t, dir, "update-ref", "refs/spindle/r/task-1", sha)
	bundle = filepath.Join(t.TempDir(), "base.bundle")
	testutil.RunGit(t, dir, "bundle", "create", bundle, "refs/spindle/r/task-1")
	return sha, bundle
}

func TestFakeRoundTrip(t *testing.T) {
	ctx := context.Background()
	h, dir := fake(t, "")
	a1, err := h.Acquire(ctx, AcquireRequest{Key: "r/1/0", Run: "r", Task: "1"})
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := h.Acquire(ctx, AcquireRequest{Key: "r/1/0", Run: "r", Task: "1"})
	if a1.Handle == "" || a1.Handle != a2.Handle || a1.Spindle == "" {
		t.Fatalf("acquire: %+v %+v", a1, a2)
	}
	sha, bundle := baseRepo(t)
	brief := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(brief, []byte("brief\n"), 0o644)
	err = h.Run(ctx, RunRequest{Handle: a1.Handle, Base: Base{SHA: sha, Bundle: bundle}, Brief: brief,
		Argv: []string{"sh", "-c", `echo x > NEW && echo '+++' > "$SPINDLE_REPORT"`}, Deadline: "2030-01-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := h.Status(ctx, a1.Handle)
	if err != nil || st.State != StateDone || st.Exit == nil || *st.Exit != 0 {
		t.Fatalf("status %+v %v", st, err)
	}
	dest := t.TempDir()
	fr, err := h.Fetch(ctx, a1.Handle, dest)
	if err != nil || fr.Base != sha {
		t.Fatalf("fetch %+v %v", fr, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "patch.diff")); !bytes.Contains(b, []byte("NEW")) {
		t.Fatalf("patch: %s", b)
	}
	if _, err := os.Stat(filepath.Join(dest, "report.md")); err != nil {
		t.Fatal(err)
	}
	if err := h.Release(ctx, a1.Handle); err != nil {
		t.Fatal(err)
	}
	if err := h.Release(ctx, a1.Handle); err != nil {
		t.Fatalf("second release: %v", err)
	}
	if st, _ := h.Status(ctx, a1.Handle); st.State != StateLost {
		t.Fatalf("released handle: %+v", st)
	}
	if got := executortest.Calls(dir); len(got) != 8 || got[0] != VerbAcquire {
		t.Fatalf("calls %v", got)
	}
}

func TestTypedErrors(t *testing.T) {
	ctx := context.Background()
	h, _ := fake(t, "capacity-once")
	_, err := h.Acquire(ctx, AcquireRequest{Key: "k"})
	var ce *helperproto.CapacityError
	if !errors.As(err, &ce) || ce.Message != "pool full" {
		t.Fatalf("capacity: %v", err)
	}
	h, _ = fake(t, "unsupported")
	_, err = h.Acquire(ctx, AcquireRequest{Key: "k"})
	var ue *helperproto.UnsupportedError
	if !errors.As(err, &ue) || ue.Line == "" {
		t.Fatalf("unsupported: %v", err)
	}
	h, _ = fake(t, "bad-base")
	a, _ := h.Acquire(ctx, AcquireRequest{Key: "k"})
	if _, err := h.Fetch(ctx, a.Handle, t.TempDir()); err != nil {
		t.Fatalf("40 zeros is a valid sha shape: %v", err)
	}
}
```

- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS; check for leftovers.
- [ ] **Step 5:** Write your report.

## Task 8: `internal/handoff`: base commit, bundle and integrate

Spec §7 (handoff contract: base commit via scratch ref or bundle; patch
plus report; the controller applies), §7.1 (`base`, head-SHA pin). Tier:
mid.

```spindle-task
id = "8"
files = ["internal/handoff/handoff.go", "internal/handoff/handoff_test.go"]
produces = ["handoff.Patch", "handoff.Report", "handoff.BaseFile", "handoff.Brief", "handoff.Bundle", "handoff.Stop", "handoff.ScratchRef", "handoff.PrepareBase", "handoff.Integrate", "handoff.DeleteRefs", "handoff.ErrBaseMismatch"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/handoff/"
risk = ["security"]
```

**Interfaces:**

```go
// Package handoff is the local side of the executor handoff contract
// (spec 7): the files of a handoff directory, the base commit sent to an
// executor, and the integration of the patch it returns.
package handoff

const (
	Patch    = "patch.diff"
	Report   = "report.md"
	BaseFile = "base"     // the base sha the fetch reply echoed
	Brief    = "brief.md" // the brief sent to the executor
	Bundle   = "base.bundle"
	Stop     = "stop.txt" // the driver's one-line stop reason
)

// ErrBaseMismatch: the patch's base is not the recorded base.
var ErrBaseMismatch = errors.New("handoff: patch base differs from the recorded base")

// ScratchRef is refs/spindle/<run>/task-<task>.
func ScratchRef(run string, task model.TaskID) string

// PrepareBase makes a scratch commit of tree with HEAD as its parent and
// the message "spindle base <ref>", points ref at it, and writes a bundle
// of ref to bundle. It returns the commit sha. The index and HEAD do not
// change.
func PrepareBase(ctx context.Context, repo *gitx.Repo, tree, ref, bundle string) (string, error)

// Integrate applies dir/patch.diff to the working tree. It returns
// ErrBaseMismatch (wrapped, with both shas) when dir/base is not want.
// An empty patch changes nothing. It runs `git apply --check` first, so a
// patch that does not apply leaves the tree as it was. The index does not
// change.
func Integrate(ctx context.Context, repo *gitx.Repo, dir, want string) error

// DeleteRefs deletes every ref under refs/spindle/<run>/.
func DeleteRefs(ctx context.Context, repo *gitx.Repo, run string) error
```

Decisions:
- `PrepareBase`: `git commit-tree <tree> -p HEAD -m ...`, `git update-ref
  <ref> <sha>`, `git bundle create <bundle> <ref>`.
- `Integrate` uses plain `git apply` (`--whitespace=nowarn`), not
  `--3way`: a three-way apply writes conflict markers into the shared
  tree, and `--3way` also writes the index. The base is the tree the step
  started from, and the file mutex keeps other tasks off the task's files,
  so a plain apply is exact. A patch that does not apply is an error that
  names the `git apply --check` output (Open readings, reading 9).
- `Integrate` reads the patch paths from `git apply --numstat -z` (so
  renames and quoted names parse) and refuses a path whose first element
  is `.spindle` or `.git`, compared case-insensitively (error
  `handoff: patch touches %s`). It also refuses a new or changed entry
  with mode 120000 (symlink) or 160000 (gitlink), read from
  `git apply --summary` (error `handoff: patch adds a symlink or gitlink at %s`):
  the remote agent runs without permission prompts and could plant a link
  out of the repo. Paths outside the task's files stay allowed: the §4.1
  promotion check needs undeclared files to reach the tree.

- [ ] **Step 1: Write the failing test** `internal/handoff/handoff_test.go`:

```go
package handoff

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
)

func repo(t *testing.T) (*gitx.Repo, string) {
	t.Helper()
	testutil.GitEnv(t)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644)
	testutil.RunGit(t, dir, "add", "-A")
	testutil.RunGit(t, dir, "commit", "-q", "-m", "init")
	r, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r, dir
}

func TestPrepareBaseAndIntegrate(t *testing.T) {
	ctx := context.Background()
	r, dir := repo(t)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644) // uncommitted work in the base
	tree, err := r.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	head := testutil.RunGit(t, dir, "rev-parse", "HEAD")
	bundle := filepath.Join(t.TempDir(), Bundle)
	sha, err := PrepareBase(ctx, r, tree, ScratchRef("run1", "3"), bundle)
	if err != nil {
		t.Fatal(err)
	}
	if testutil.RunGit(t, dir, "rev-parse", "HEAD") != head {
		t.Fatal("HEAD moved")
	}
	if testutil.RunGit(t, dir, "rev-parse", sha+"^{tree}") != tree {
		t.Fatal("base commit tree")
	}
	if out := testutil.RunGit(t, dir, "bundle", "list-heads", bundle); !strings.Contains(out, sha) {
		t.Fatalf("bundle heads: %s", out)
	}

	// A remote clone of the base adds b.txt; its patch comes back.
	clone := t.TempDir()
	testutil.RunGit(t, clone, "init", "-q")
	testutil.RunGit(t, clone, "fetch", "-q", bundle, "refs/*:refs/spindle-base/*")
	testutil.RunGit(t, clone, "checkout", "-q", sha)
	os.WriteFile(filepath.Join(clone, "b.txt"), []byte("new\n"), 0o644)
	testutil.RunGit(t, clone, "add", "-A")
	hand := t.TempDir()
	os.WriteFile(filepath.Join(hand, Patch), []byte(testutil.RunGit(t, clone, "diff", "--binary", "--cached", sha)+"\n"), 0o644)
	os.WriteFile(filepath.Join(hand, BaseFile), []byte(sha+"\n"), 0o644)

	if err := Integrate(ctx, r, hand, strings.Repeat("0", 40)); !errors.Is(err, ErrBaseMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	if err := Integrate(ctx, r, hand, sha); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "b.txt")); string(b) != "new\n" {
		t.Fatalf("b.txt = %q", b)
	}
	if out := testutil.RunGit(t, dir, "diff", "--cached", "--name-only"); out != "" {
		t.Fatalf("index changed: %s", out)
	}
	if err := DeleteRefs(ctx, r, "run1"); err != nil {
		t.Fatal(err)
	}
	if out := testutil.RunGit(t, dir, "for-each-ref", "refs/spindle/"); out != "" {
		t.Fatalf("refs left: %s", out)
	}
}

func TestIntegrateLeavesTreeOnFailure(t *testing.T) {
	ctx := context.Background()
	r, dir := repo(t)
	hand := t.TempDir()
	patch := "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-zzz\n+yyy\n"
	os.WriteFile(filepath.Join(hand, Patch), []byte(patch), 0o644)
	os.WriteFile(filepath.Join(hand, BaseFile), []byte("abc\n"), 0o644)
	if err := Integrate(ctx, r, hand, "abc"); err == nil {
		t.Fatal("a patch that does not apply must fail")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "one\n" {
		t.Fatalf("a.txt changed: %q", b)
	}
	os.WriteFile(filepath.Join(hand, Patch), nil, 0o644)
	if err := Integrate(ctx, r, hand, "abc"); err != nil {
		t.Fatalf("empty patch: %v", err)
	}
	for name, patch := range map[string]string{
		"symlink": "diff --git a/l b/l\nnew file mode 120000\n--- /dev/null\n+++ b/l\n@@ -0,0 +1 @@\n+/etc\n\\ No newline at end of file\n",
		"dotgit":  "diff --git a/.GIT/x b/.GIT/x\nnew file mode 100644\n--- /dev/null\n+++ b/.GIT/x\n@@ -0,0 +1 @@\n+x\n",
	} {
		os.WriteFile(filepath.Join(hand, Patch), []byte(patch), 0o644)
		if err := Integrate(ctx, r, hand, "abc"); err == nil || !strings.Contains(err.Error(), "handoff: patch") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
```

- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 9: Handle bookkeeping: record, retire, release with retries

Spec §7.1 (idempotency key, handles, release events, release after the
engine lock, failed release is a ledger note and is retried). Tier: mid.

```spindle-task
id = "9"
files = ["internal/executor/handles.go", "internal/executor/handles_test.go"]
produces = ["executor.Due", "executor.Current", "executor.NextKey", "executor.Record", "executor.Update", "executor.ErrRetired", "executor.Retire", "executor.Release", "executor.ReleaseWorkspace", "executor.WriterJob"]
consumes = ["state.ExecHandle", "ItemState.Handles", "Store.EngineLock", "state.RunIDs", "executor.Helper", "executortest.MaybeRun"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/executor/"
risk = ["cross-module-invariant", "concurrency"]
```

**Interfaces:**

```go
// Due is a retired entry whose release the helper has not confirmed.
// Handle is empty when the driver recorded the key but no acquire reply.
type Due struct {
	Task                model.TaskID
	Key, Handle, Helper string
}

// ErrRetired: Update found the entry retired (a pass retired it after the
// driver read state without the lock).
var ErrRetired = errors.New("executor: handle is retired")

// Current returns the task's usable entry: the last one that is neither
// retired nor lost; nil when there is none or it is nil. Its Handle may be
// empty (key recorded, acquire not answered yet).
func Current(it *state.ItemState) *state.ExecHandle

// NextKey is "<run>/<task>/<n>", n = the task's handles that are retired
// or lost (spec 7.1: n counts released or lost handles, not attempts).
func NextKey(run string, task model.TaskID, it *state.ItemState) string

// WriterJob reports a job of a task's writer step (task-<id>/implement or
// task-<id>/fix-<n>) and returns the task.
func WriterJob(j jobs.Job) (model.TaskID, bool)

// Retire marks the handles that must go and returns every retired handle
// with no recorded release, sorted by task then key. It mutates rs; the
// caller saves rs under the engine lock. leaves is the set of plan leaves;
// nil means the plan is unknown (no handle retires for a dropped task).
// now is the jobs.State clock.
func Retire(rs *state.RunState, all []jobs.Job, leaves map[model.TaskID]bool, now time.Time) []Due

// Record stores h in the task's handles under the engine lock. An entry
// with the same Key is replaced (a key recorded before acquire gets its
// handle; an acquire repeated after a crash).
func Record(store *state.Store, task model.TaskID, h state.ExecHandle) error

// Update changes the task's entry with key under the engine lock. It
// returns ErrRetired, and changes nothing, when the entry is retired.
func Update(store *state.Store, task model.TaskID, key string, fn func(*state.ExecHandle)) error

// Release releases each due entry, outside any lock. An entry with no
// handle first calls acquire with its key (bound 2 min; acquire is
// idempotent, so a helper that saw the key returns its handle), then
// release; an acquire answered with exit 75 means the helper holds
// nothing for the key, and the entry counts as released. On exit 0 it
// marks the entry Released under the engine lock. On a failure it records
// ReleaseErr and ReleaseTried, and appends the ledger note
// `release of handle <h> (key <k>) failed: <err>; the next pass retries it`
// only when the error text differs from the recorded one. Without force,
// an entry whose last try failed less than 5 min before now is skipped.
// Run end and the stop hook pass force.
func Release(ctx context.Context, store *state.Store, due []Due, now time.Time, force bool, stderr io.Writer)

// ReleaseWorkspace retires and releases the due entries of every run in
// the workspace except skipRun (finished, replaced or abandoned runs that
// no pass loads any more). It first reads each state without a lock and
// skips runs with no entry that is retirable or retired and unreleased;
// for the others it takes that run's engine lock, runs Retire (leaves
// nil) and saves, unlocks, then calls Release without force.
func ReleaseWorkspace(ctx context.Context, repoRoot, skipRun string, now time.Time, stderr io.Writer)
```

Decisions (the retire rule; Open readings, reading 3, explains it):
- Skip a handle that is already retired. A handle retires when any of:
  1. the run has finished (`rs.Finished != nil`);
  2. no writer job of the task is alive, and the task's item is committed;
  3. no writer job of the task is alive, `leaves != nil`, and the task is
     not in `leaves` (replan dropped or split it);
  4. no writer job of the task is alive, and the driver job that last used
     the handle ended without exit 0: a non-zero exit, a stop by spindle,
     or a lost job (`jobs.State` = lost). That job is `h.Job` when set
     (the driver records it, Task 10), else the task's latest writer job
     by `Started`. Do not compare job start with `h.Acquired`: a driver
     job always starts before its own acquire. A driver that exited 0
     keeps the handle for the fix rounds.
  5. the entry has no handle (key recorded, no acquire reply), no writer
     job of the task is alive, and the job `h.Job` is not alive (ended or
     lost; Open readings, reading 6).
- `Lost` handles are retired by the driver itself (Task 10).
- `Release` uses `Due.Helper`, the path that acquired the handle, so a
  config change mid-run still releases on the right helper. A missing
  helper file is a failure (note, retry), never a silent drop.
- `Record` and `Update` take `store.EngineLock()`, then `store.Update`.
  Never call them while the same process holds the engine lock.

- [ ] **Step 1: Write the failing test** `internal/executor/handles_test.go`:

```go
package executor

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor/executortest"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

var t0 = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

func exitJob(id, step string, start time.Time, code int) jobs.Job {
	end := start.Add(time.Minute)
	return jobs.Job{ID: id, Step: step, Started: start, Ended: &end, ExitCode: &code}
}

func runWith(handles ...state.ExecHandle) *state.RunState {
	return &state.RunState{ID: "r", Steps: map[string]*state.StepRecord{},
		Items: map[model.TaskID]*state.ItemState{"1": {Handles: handles}}}
}

func TestNextKeyAndCurrent(t *testing.T) {
	it := &state.ItemState{}
	if NextKey("r", "1", it) != "r/1/0" || Current(it) != nil {
		t.Fatal("empty item")
	}
	it.Handles = []state.ExecHandle{{Key: "r/1/0", Retired: true}, {Key: "r/1/1", Lost: true, Retired: true}, {Key: "r/1/2"}}
	if NextKey("r", "1", it) != "r/1/2" || Current(it).Key != "r/1/2" {
		t.Fatalf("NextKey %s Current %+v", NextKey("r", "1", it), Current(it))
	}
}

func TestRetireRules(t *testing.T) {
	h := state.ExecHandle{Key: "r/1/0", Handle: "h", Helper: "/x", Acquired: t0}
	leaves := map[model.TaskID]bool{"1": true}

	rs := runWith(h)
	ok := []jobs.Job{exitJob("j1", "task-1/implement", t0.Add(time.Minute), 0)}
	if due := Retire(rs, ok, leaves, t0); len(due) != 0 {
		t.Fatalf("exit 0 keeps the handle: %v", due)
	}
	// The real order: the driver job starts, then acquires and records.
	early := state.ExecHandle{Key: "r/1/0", Handle: "h", Helper: "/x", Acquired: t0, Job: "j0"}
	rs = runWith(early)
	first := []jobs.Job{exitJob("j0", "task-1/implement", t0.Add(-time.Minute), 1)}
	if due := Retire(rs, first, leaves, t0); len(due) != 1 || !rs.Items["1"].Handles[0].Retired {
		t.Fatalf("the acquiring driver failed: %v", due)
	}
	rs = runWith(h)
	bad := append(ok, exitJob("j2", "task-1/fix-1", t0.Add(5*time.Minute), 1))
	if due := Retire(rs, bad, leaves, t0); len(due) != 1 || !rs.Items["1"].Handles[0].Retired {
		t.Fatalf("a failed driver retires: %v", due)
	}

	rs = runWith(h)
	rs.Items["1"].Committed = true
	if due := Retire(rs, nil, leaves, t0); len(due) != 1 {
		t.Fatalf("commit retires: %v", due)
	}

	rs = runWith(h)
	if due := Retire(rs, nil, map[model.TaskID]bool{}, t0); len(due) != 1 {
		t.Fatalf("a dropped task retires: %v", due)
	}
	rs = runWith(h)
	if due := Retire(rs, nil, nil, t0); len(due) != 0 {
		t.Fatalf("an unknown plan keeps the handle: %v", due)
	}
	rs = runWith(h)
	end := t0
	rs.Finished = &end
	if due := Retire(rs, nil, nil, t0); len(due) != 1 {
		t.Fatalf("run end retires: %v", due)
	}
	rs = runWith(state.ExecHandle{Key: "r/1/0", Retired: true, Released: true})
	if due := Retire(rs, nil, leaves, t0); len(due) != 0 {
		t.Fatalf("a released handle is not due: %v", due)
	}
	// Rule 5: a key with no handle, its driver gone.
	rs = runWith(state.ExecHandle{Key: "r/1/0", Helper: "/x", Job: "j9"})
	gone := []jobs.Job{exitJob("j9", "task-1/implement", t0, 1)}
	if due := Retire(rs, gone, leaves, t0); len(due) != 1 || due[0].Handle != "" {
		t.Fatalf("handle-less entry: %v", due)
	}
}

func TestRecordUpdateRelease(t *testing.T) {
	st, err := state.NewRun(t.TempDir(), &state.RunState{ID: "r",
		Items: map[model.TaskID]*state.ItemState{"1": {}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv(executortest.EnvDir, dir)
	h := state.ExecHandle{Key: "r/1/0", Handle: "h1", Helper: os.Args[0], Acquired: t0}
	if err := Record(st, "1", h); err != nil {
		t.Fatal(err)
	}
	if err := Record(st, "1", h); err != nil { // same key: replaced, not appended
		t.Fatal(err)
	}
	if err := Update(st, "1", "r/1/0", func(e *state.ExecHandle) { e.Retired = true }); err != nil {
		t.Fatal(err)
	}
	rs, _ := st.Load()
	if n := len(rs.Items["1"].Handles); n != 1 || !rs.Items["1"].Handles[0].Retired {
		t.Fatalf("handles %+v", rs.Items["1"].Handles)
	}
	if err := Update(st, "1", "r/1/0", func(e *state.ExecHandle) { e.Base = "x" }); !errors.Is(err, ErrRetired) {
		t.Fatalf("update of a retired entry: %v", err)
	}

	due := []Due{{Task: "1", Key: "r/1/0", Handle: "h1", Helper: os.Args[0]}}
	t.Setenv(executortest.EnvMode, "fail-release")
	Release(context.Background(), st, due, t0, false, os.Stderr)
	Release(context.Background(), st, due, t0.Add(6*time.Minute), false, os.Stderr) // same error: no second note
	rs, _ = st.Load()
	evs, _ := st.ReadLedger()
	if rs.Items["1"].Handles[0].Released || len(evs) != 1 || !strings.Contains(evs[0].Text, "the next pass retries it") {
		t.Fatalf("failed release: %+v %+v", rs.Items["1"].Handles[0], evs)
	}
	before := len(executortest.Calls(dir))
	t.Setenv(executortest.EnvMode, "")
	Release(context.Background(), st, due, t0.Add(7*time.Minute), false, os.Stderr) // throttled: tried 1 min ago
	if len(executortest.Calls(dir)) != before {
		t.Fatal("a retry within 5 min must be skipped")
	}
	Release(context.Background(), st, due, t0.Add(7*time.Minute), true, os.Stderr) // force
	rs, _ = st.Load()
	if !rs.Items["1"].Handles[0].Released {
		t.Fatal("release not recorded")
	}
}

func TestReleaseRecoversKeyWithoutHandle(t *testing.T) {
	st, err := state.NewRun(t.TempDir(), &state.RunState{ID: "r",
		Items: map[model.TaskID]*state.ItemState{"1": {}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv(executortest.EnvDir, dir)
	h := Helper{Path: os.Args[0], Env: []string{executortest.EnvDir + "=" + dir}}
	a, _ := h.Acquire(context.Background(), AcquireRequest{Key: "r/1/0"}) // the helper saw the key; the driver died
	if err := Record(st, "1", state.ExecHandle{Key: "r/1/0", Helper: os.Args[0], Retired: true}); err != nil {
		t.Fatal(err)
	}
	Release(context.Background(), st, []Due{{Task: "1", Key: "r/1/0", Helper: os.Args[0]}}, t0, true, os.Stderr)
	calls := strings.Join(executortest.Calls(dir), " ")
	if calls != "acquire acquire release" {
		t.Fatalf("calls %q (handle %s)", calls, a.Handle)
	}
	rs, _ := st.Load()
	if e := rs.Items["1"].Handles[0]; !e.Released || e.Handle != a.Handle {
		t.Fatalf("entry %+v", e)
	}
}

func TestReleaseWorkspaceFinishedRun(t *testing.T) {
	root := t.TempDir()
	dir := t.TempDir()
	t.Setenv(executortest.EnvDir, dir)
	end := t0
	if _, err := state.CreateRun(root, &state.RunState{ID: "old", Finished: &end,
		Items: map[model.TaskID]*state.ItemState{"1": {Handles: []state.ExecHandle{{Key: "old/1/0", Handle: "h1", Helper: os.Args[0]}}}}}); err != nil {
		t.Fatal(err)
	}
	ReleaseWorkspace(context.Background(), root, "new", t0, os.Stderr)
	rs, _ := state.Open(root, "old").Load()
	if e := rs.Items["1"].Handles[0]; !e.Retired || !e.Released {
		t.Fatalf("entry %+v", e)
	}
}
```

  Also add one test of rule 2 with an alive writer job: start a real
  `sleep 20` job with `startTracked` (Task 7's `TestMain` wiring: the
  supervisor re-exec and the survivor check), assert that `Retire` keeps
  the handle while it is alive, stop it with `jobs.Stop` by its job id,
  and assert that `Retire` then retires it.
- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS; check for leftovers.
- [ ] **Step 5:** Write your report.

## Task 10: The driver: `spindle executor drive <step>`

Spec §7.1 (step mapping, verbs, argv and env, base, idempotency, handles,
polling, deadlines, head-SHA pin, remote host version), §4.6 (resume off:
a fresh agent with a summary each round), §3.9 (idle watcher). Tier: mid.

```spindle-task
id = "10"
files = ["internal/executor/drive/drive.go", "internal/executor/drive/brief.go", "internal/executor/drive/drive_test.go"]
produces = ["drive.Drive", "drive.Deps", "drive.ExitHandoff", "drive.ExitInfra", "drive.ExitUsage", "drive.ExitStop", "drive.PollEvery"]
consumes = ["config.Executor", "Config.Executor", "Config.Resolve", "harness.HeadlessArgv", "harness.HeadlessRequest", "executor.Helper", "executor.Current", "executor.NextKey", "executor.Record", "executor.Update", "executor.ErrRetired", "handoff.PrepareBase", "handoff.ScratchRef", "Store.HandoffDir", "StepRecord.Remote", "jobs.Requeue", "jobs.Admitted", "templates.Get", "version.String"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/executor/drive/"
risk = ["process-control", "cross-module-invariant"]
```

**Interfaces:**

```go
// Package drive runs a remote writer step through the executor helper
// (spec 7.1) and checks helpers against the protocol.
package drive

const (
	ExitHandoff = 0 // patch.diff and report.md are in the handoff directory
	ExitInfra   = 1 // infrastructure failure: the step runs again
	ExitUsage   = 2
	ExitStop    = 3 // the run needs the human; stop.txt holds the reason
)

// PollEvery is the status poll interval.
const PollEvery = 15 * time.Second

// prompt is the headless prompt. The helper sets SPINDLE_BRIEF and
// SPINDLE_REPORT in the run's environment.
const prompt = "Read the file named by the SPINDLE_BRIEF environment variable and follow it. " +
	"Write your report to the file named by the SPINDLE_REPORT environment variable. Do not commit."

// Deps are the replaceable parts of the driver. Zero values use the real ones.
type Deps struct {
	Headless func(harnessName string, r harness.HeadlessRequest) ([]string, error) // nil: harness.HeadlessArgv
	Poll     time.Duration                                                     // 0: PollEvery
}

// Drive runs step and returns the driver exit code. root is any directory
// in the repo. stdout gets one line per poll; stderr is the job log.
func Drive(ctx context.Context, root, step string, stdout, stderr io.Writer, d Deps) int

// remoteBrief (brief.go, unexported) is the brief sent to the executor: the role's template, a
// "## Remote run" section (write the report to $SPINDLE_REPORT; no
// commits; spindle run works on the host), the local brief, and each
// input file inlined under "## Input: <base name>", keeping the last
// 64 KiB of a larger file with the line "(first <n> bytes cut)".
func remoteBrief(template, brief string, inputs []string) (string, error)
```

Algorithm (each failure path writes its reason to stderr; a stop also
writes the one-line reason to `<handoff>/stop.txt`):

1. Open the repo and the active run; load state without the lock. The
   record `rs.Steps[step]` must exist, be running and have `Remote` set;
   else exit 2 with `spindle executor drive: <step> is not a running remote writer step`.
2. Load config. `Executor.Kind` must be `remote` with a helper; else stop
   (`executor.kind is not remote` / `executor.helper is empty`). Handoff
   dir = `store.HandoffDir(step, rec.Attempt)`; create it; remove a stale
   `patch.diff`, `report.md`, `base` and `stop.txt`.
3. Resolve the model: `cfg.Resolve(rec.Role, leafFiles, rec.Tier)` with the
   leaf's files from the plan at `rs.PlanPath`. Build
   `argv = Headless(cfg.Harness, HeadlessRequest{Model, Effort, prompt})`;
   an error is a stop. On the advisor rung, print one stderr line
   `advisor rung: the remote run uses the base model without the advisor`.
4. Remote brief: `templates.Get("implementer")` or `("fixer")` by role,
   the local brief `store.BriefPath(step, rec.Attempt)`, `rec.Inputs`;
   write `remoteBrief(...)` to `<handoff>/brief.md`.
5. Handle: `e := executor.Current(item)`.
   - `e == nil`: record the key first: `executor.Record` with
     `Key = NextKey(rs.ID, task, item)`, `Helper` = the configured path,
     `Job = $SPINDLE_JOB`, empty `Handle`. Then acquire with that key.
   - `e` with an empty `Handle` (a crashed driver recorded the key): acquire
     with `e.Key` (idempotent: the same handle comes back if the helper saw
     the key).
   - `e` with a handle: use it.
   On `*helperproto.CapacityError`: print `queued: <message>`; inside a
   job (`$SPINDLE_JOB` set), call `jobs.Requeue(store.JobsDir(), $SPINDLE_JOB, "executor: <message>")`
   (the job shows as queued in `next`, `spindle jobs` and the
   `queue_minutes` chase); wait one poll interval and repeat. After the
   acquire reply, inside a job, call `jobs.Admitted(...)`: it restarts the
   job's deadline at now + budget, so queue time never eats the agent's
   time. A reply whose `spindle` differs from `version.String()` is a
   stop: `remote host runs spindle <x>; this driver is <y>`. Store the
   handle (`executor.Record` with the same key, `Acquired` = now)
   **before** `run`.
6. Base: `handoff.PrepareBase(ctx, repo, rec.BaseTree, handoff.ScratchRef(rs.ID, task), <handoff>/base.bundle)`;
   `executor.Update` sets the entry's `Base` to the sha and `Job` to
   `$SPINDLE_JOB` before `run`. `executor.ErrRetired` from any `Update`
   (a pass retired the entry after the driver read state): re-read state
   and go back to step 5, which takes the next key.
7. `run` with the handle, base, `<handoff>/brief.md`, argv, env and
   deadline. Env: `SPINDLE_RUN`, `SPINDLE_STEP`, `SPINDLE_JOB` and
   `SPINDLE_OWNER` from the driver's own environment (the job's tags),
   plus each `pass_env` name that is set (a name that is not set prints
   one stderr line and is skipped). Deadline, computed at this moment:
   the `Deadline` that `jobs.Admitted` returned (or, inside a job that
   never queued, the job record's `Deadline`); outside a job, now plus
   `deadlines.agent_minutes`. A deadline at or before now + 1 min is
   replaced by now + `agent_minutes`: the remote deadline is never in the
   past. RFC 3339 UTC. After `run` returns 0, delete
   `<handoff>/base.bundle` (the helper copied it during `run`).
8. Poll `status` every `Poll`; print one line per poll
   (`status: <state> (<elapsed>)`), so the idle watcher stays quiet. A
   failed status call is retried twice, one interval apart, before it is
   an infrastructure failure (status is idempotent). `lost`: set the
   handle `Lost` and `Retired` (`executor.Update`), exit 1.
9. On `done` or `failed`: `fetch` into the handoff dir (one retry). The
   reply base must equal the sha; else exit 1 (`fetch echoed base <x>,
   want <y>`). Write the sha to `<handoff>/base`. A missing `report.md` is
   exit 1. Print `handoff ready: spindle done <step> --file <report>` and
   exit 0. A `failed` remote run still exits 0 when the report exists: the
   report's status carries the result.
- Error mapping for every call: `*helperproto.UnsupportedError` is a stop
  whose reason quotes `Line`; `*helperproto.CapacityError` outside
  acquire and `*helperproto.FailureError` are exit 1.
- The driver never takes the engine lock itself except through
  `executor.Record` and `executor.Update`.

- [ ] **Step 1: Write the failing test** `internal/executor/drive/drive_test.go`.
  The test builds a run directly in state (no engine import: the engine
  task runs in the same batch). Its `TestMain` carries the same three
  roles as Task 7's (fake helper through `MaybeRun`, the
  `SPINDLE_TEST_SUPERVISE` branch with `jobs.SupervisorCommand`, and the
  `startTracked` / `survivors` registry with the survivor check after
  `m.Run`): copy that code from `internal/executor/protocol_test.go`.
  Task 11's tests in this package use it.

```go
package drive

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/executortest"
	"github.com/stanlrt/spindle/internal/harness"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/workspace"
)

// TestMain, startTracked and survivors: as in internal/executor/protocol_test.go.

const plan = "# P\n\n```spindle-run\ntype = \"feat\"\nslug = \"d\"\n```\n\n## Task 1: A\n\n```spindle-task\nid = \"1\"\nfiles = [\"a.txt\"]\nrisk = []\n```\n"

// remoteRun makes a repo with a run whose task-1/implement record is a
// running remote writer, and a config that points at the fake helper.
func remoteRun(t *testing.T, mode string) (root string, st *state.Store, fakeDir string) {
	t.Helper()
	testutil.GitEnv(t)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	for _, k := range []string{"SPINDLE_RUN", "SPINDLE_STEP", "SPINDLE_JOB", "SPINDLE_OWNER"} {
		t.Setenv(k, "") // never inherit the tags of an outer spindle job
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	root, _ = filepath.EvalSymlinks(t.TempDir())
	testutil.RunGit(t, root, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(root, "README.md"), []byte("hi\n"), 0o644)
	testutil.RunGit(t, root, "add", "-A")
	testutil.RunGit(t, root, "commit", "-q", "-m", "init")
	os.MkdirAll(filepath.Join(root, workspace.Dir), 0o755)
	os.WriteFile(filepath.Join(root, workspace.Dir, "spindle.toml"),
		[]byte("[executor]\nkind = \"remote\"\nhelper = \""+os.Args[0]+"\"\n"), 0o644)
	planPath := filepath.Join(root, workspace.Dir, "plan.md")
	os.WriteFile(planPath, []byte(plan), 0o644)
	tree := testutil.RunGit(t, root, "rev-parse", "HEAD^{tree}")
	st, err := state.NewRun(root, &state.RunState{ID: "r1", PlanPath: planPath, Mode: "quick",
		BaseCommit: testutil.RunGit(t, root, "rev-parse", "HEAD"), Created: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(rs *state.RunState) error {
		rs.Items[model.TaskID("1")] = &state.ItemState{BaseTree: tree}
		rs.Steps["task-1/implement"] = &state.StepRecord{ID: "task-1/implement", Kind: model.StepKindAgent,
			Role: model.RoleImplementer, Task: "1", State: state.StepRunning, Attempt: 1, BaseTree: tree,
			Remote: true, Started: time.Now().UTC()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(st.BriefPath("task-1/implement", 1)), 0o755)
	os.WriteFile(st.BriefPath("task-1/implement", 1), []byte("# Task 1\n"), 0o644)
	fakeDir = t.TempDir()
	t.Setenv(executortest.EnvDir, fakeDir)
	t.Setenv(executortest.EnvMode, mode)
	return root, st, fakeDir
}

// scripted replaces the harness argv with a shell script run on the "remote" checkout.
func scripted(script string) Deps {
	return Deps{Poll: 10 * time.Millisecond, Headless: func(string, harness.HeadlessRequest) ([]string, error) {
		return []string{"sh", "-c", script}, nil
	}}
}

func TestDriveHandoff(t *testing.T) {
	root, st, fakeDir := remoteRun(t, "slow")
	var out, errb bytes.Buffer
	code := Drive(context.Background(), root, "task-1/implement", &out, &errb,
		scripted(`echo remote > a.txt && printf '+++\nstatus = "done"\ntests = "t"\n+++\n' > "$SPINDLE_REPORT"`))
	if code != ExitHandoff {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, out.String(), errb.String())
	}
	dir := st.HandoffDir("task-1/implement", 1)
	patch, _ := os.ReadFile(filepath.Join(dir, "patch.diff"))
	base, _ := os.ReadFile(filepath.Join(dir, "base"))
	if !strings.Contains(string(patch), "+remote") || len(strings.TrimSpace(string(base))) != 40 {
		t.Fatalf("patch %q base %q", patch, base)
	}
	if strings.Count(out.String(), "status: ") < 3 {
		t.Fatalf("one line per poll: %q", out.String())
	}
	rs, _ := st.Load()
	h := executor.Current(rs.Items["1"])
	if h == nil || h.Key != "r1/1/0" || h.Base != strings.TrimSpace(string(base)) || h.Helper != os.Args[0] {
		t.Fatalf("handle %+v", h)
	}
	if testutil.RunGit(t, root, "status", "--porcelain", "--", "a.txt") != "" {
		t.Fatal("the driver must not touch the shared tree")
	}
	// A fix round reuses the handle.
	if code := Drive(context.Background(), root, "task-1/implement", &out, &errb,
		scripted(`printf '+++\nstatus = "done"\ntests = "t"\n+++\n' > "$SPINDLE_REPORT"`)); code != ExitHandoff {
		t.Fatalf("second round exit %d: %s", code, errb.String())
	}
	if n := strings.Count(strings.Join(executortest.Calls(fakeDir), " "), "acquire"); n != 1 {
		t.Fatalf("acquire called %d times", n)
	}
}

func TestDriveStopsAndFails(t *testing.T) {
	cases := []struct {
		mode, script string
		want         int
		stop         string
	}{
		{"unsupported", "true", ExitStop, "supported protocol versions: 1"},
		{"old-spindle", "true", ExitStop, "remote host runs spindle v0.0.0-other"},
		{"lost", "true", ExitInfra, ""},
		{"bad-base", `printf '+++\nstatus = "done"\n+++\n' > "$SPINDLE_REPORT"`, ExitInfra, ""},
		{"", "true", ExitInfra, ""}, // no report
	}
	for _, c := range cases {
		t.Run(c.mode+"/"+c.script, func(t *testing.T) {
			root, st, _ := remoteRun(t, c.mode)
			var out, errb bytes.Buffer
			if code := Drive(context.Background(), root, "task-1/implement", &out, &errb, scripted(c.script)); code != c.want {
				t.Fatalf("exit %d, want %d: %s", code, c.want, errb.String())
			}
			stop, _ := os.ReadFile(filepath.Join(st.HandoffDir("task-1/implement", 1), "stop.txt"))
			if c.stop != "" && !strings.Contains(string(stop), c.stop) {
				t.Fatalf("stop.txt %q", stop)
			}
			if c.mode == "lost" {
				rs, _ := st.Load()
				if hs := rs.Items["1"].Handles; len(hs) != 1 || !hs[0].Lost || !hs[0].Retired {
					t.Fatalf("lost handle %+v", hs)
				}
			}
		})
	}
}

func TestDriveQueuesOnCapacity(t *testing.T) {
	root, st, _ := remoteRun(t, "capacity-once")
	var out, errb bytes.Buffer
	code := Drive(context.Background(), root, "task-1/implement", &out, &errb,
		scripted(`printf '+++\nstatus = "done"\n+++\n' > "$SPINDLE_REPORT"`))
	if code != ExitHandoff || !strings.Contains(out.String(), "queued: pool full") {
		t.Fatalf("exit %d out %q", code, out.String())
	}
	_ = st // outside a job the driver prints the queue line only; Task 16 tests Requeue
}

func TestDriveReusesRecordedKey(t *testing.T) {
	root, st, fakeDir := remoteRun(t, "")
	// A crashed driver recorded the key, and the helper saw it.
	h := executor.Helper{Path: os.Args[0]}
	a, err := h.Acquire(context.Background(), executor.AcquireRequest{Key: "r1/1/0", Run: "r1", Task: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.Record(st, "1", state.ExecHandle{Key: "r1/1/0", Helper: os.Args[0], Job: "gone"}); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Drive(context.Background(), root, "task-1/implement", &out, &errb,
		scripted(`printf '+++\nstatus = "done"\n+++\n' > "$SPINDLE_REPORT"`)); code != ExitHandoff {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	rs, _ := st.Load()
	if hs := rs.Items["1"].Handles; len(hs) != 1 || hs[0].Handle != a.Handle {
		t.Fatalf("entries %+v, want one with handle %s", hs, a.Handle)
	}
	if n := strings.Count(strings.Join(executortest.Calls(fakeDir), " "), "acquire"); n != 2 {
		t.Fatalf("acquire calls %d (test + driver, same key)", n)
	}
	if _, err := os.Stat(filepath.Join(st.HandoffDir("task-1/implement", 1), "base.bundle")); !os.IsNotExist(err) {
		t.Fatal("base.bundle must go after run")
	}
}

func TestRemoteBriefInlinesInputs(t *testing.T) {
	in := filepath.Join(t.TempDir(), "review.md")
	os.WriteFile(in, []byte(strings.Repeat("x", 70*1024)), 0o644)
	got, err := remoteBrief("TEMPLATE", "# Task 1", []string{in})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"TEMPLATE", "## Remote run", "SPINDLE_REPORT", "# Task 1", "## Input: review.md", "bytes cut"} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q", want)
		}
	}
}
```

- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS; check for leftovers.
- [ ] **Step 5:** Write your report.

## Task 11: Conformance, the `spindle executor` command, the stop hook

Spec §7.1 "Conformance", release from `spindle stop`, §3.1 (command row).
Tier: mid.

```spindle-task
id = "11"
files = ["internal/executor/drive/conformance.go", "internal/executor/drive/command.go", "internal/executor/drive/conformance_test.go", "internal/executor/install.go", "internal/executor/install_test.go", "cmd/spindle/cmd_executor.go"]
produces = ["drive.Conformance", "drive.Violation", "drive.ConformOpts", "drive.ExecutorCommand", "executor.Install"]
consumes = ["jobs.OnStopped", "executor.Retire", "executor.Release", "drive.Drive", "drive.Deps", "drive.ExitStop", "handoff.PrepareBase"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/executor/..."
risk = ["process-control"]
```

**Interfaces:**

```go
// conformance.go
// Violation is one broken protocol rule.
type Violation struct{ Check, Detail string }

// ConformOpts: Poll is the status interval (0: 1 s); Wait bounds the wait
// for done (0: 5 min); Env adds KEY=VALUE for the helper.
type ConformOpts struct {
	Poll, Wait time.Duration
	Env        []string
}

// Conformance runs the spec 7.1 checks against helper in a throwaway repo
// and returns every violation. The error is for local failures (no git,
// no temp dir), not for helper faults.
func Conformance(ctx context.Context, helper string, o ConformOpts) ([]Violation, error)

// command.go
// ExecutorCommand is `spindle executor drive <step>` and
// `spindle executor test <helper>`.
func ExecutorCommand() cli.Command

// internal/executor/install.go
// Install registers the stop hook: when `spindle stop` stops a writer job
// of a run, it retires and releases that task's handles from the stop
// command's own process.
func Install()
```

`cmd/spindle/cmd_executor.go`:
`func init() { cli.Register(drive.ExecutorCommand()); executor.Install() }`.

Decisions:
- Conformance checks, in order, each with its check name (Task 15 lists
  them): `version-999` (one call `acquire` with
  `SPINDLE_EXECUTOR_VERSION=999`: exit 3 and exactly one non-empty
  stderr line), `acquire-idempotent` (two acquires with key
  `conformance/<random>/0` give one handle), `run` (exit 0), `status-done`
  (poll until `done`, exit 0, within `Wait`), `fetch-base` (the reply
  echoes the base), `fetch-patch` (`git apply --check` of `patch.diff` on
  the base passes, and the patch adds `SPINDLE_TEST`), `status-unknown`
  (`status` on `unknown-<random>` replies `lost`), `release-twice` (two
  releases, exit 0 both), `replies-parse` (every reply parsed; recorded
  for the first call that did not). The argv is
  `["sh", "-c", "echo spindle-test > SPINDLE_TEST"]`. A missing
  `report.md` is no violation here (the argv writes none).
- `spindle executor test <helper>` prints `ok <check>` or
  `FAIL <check>: <detail>` per check, then `conformance: <n> violations`;
  exit 0 with none, 1 with any, 2 on usage. A helper path that is not
  absolute is resolved against the working directory.
- `spindle executor drive <step>` calls `Drive(ctx, cwd, step, stdout,
  stderr, Deps{})` and returns its code.
- Stop hook body: `executor.WriterJob(j)` must match; open the repo at
  `j.Dir`, the active run; `j.Run` must equal `jobs.RunToken(root,
  rs.ID)`; take `store.EngineLock()`, `store.Update` with `Retire(rs,
  jobs.List(store.JobsDir()), nil, now)`, unlock; then `Release(...,
  force=true)` outside the lock. Every error prints one stderr line and
  never changes the stop command's exit code.

- [ ] **Step 1: Write the failing test** `internal/executor/drive/conformance_test.go`:

```go
package drive

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor/executortest"
	"github.com/stanlrt/spindle/internal/testutil"
)

func conform(t *testing.T, mode string) []Violation {
	t.Helper()
	testutil.GitEnv(t)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	env := []string{executortest.EnvDir + "=" + t.TempDir(), executortest.EnvMode + "=" + mode}
	vs, err := Conformance(context.Background(), os.Args[0], ConformOpts{Poll: 10 * time.Millisecond, Wait: 20 * time.Second, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	return vs
}

func checks(vs []Violation) string {
	var s []string
	for _, v := range vs {
		s = append(s, v.Check)
	}
	return strings.Join(s, ",")
}

func TestConformancePasses(t *testing.T) {
	if vs := conform(t, "slow"); len(vs) != 0 {
		t.Fatalf("violations: %+v", vs)
	}
}

func TestConformanceFindsFaults(t *testing.T) {
	for mode, want := range map[string]string{
		"new-handle":   "acquire-idempotent",
		"bad-base":     "fetch-base",
		"fail-release": "release-twice",
		"no-exit3":     "version-999",
	} {
		if got := checks(conform(t, mode)); !strings.Contains(got, want) {
			t.Errorf("%s: violations %q, want %q", mode, got, want)
		}
	}
}

func TestExecutorTestCommand(t *testing.T) {
	testutil.GitEnv(t)
	t.Setenv(executortest.EnvDir, t.TempDir())
	var out, errb bytes.Buffer
	code := ExecutorCommand().Run(context.Background(), []string{"test", os.Args[0]}, &out, &errb)
	if code != 0 || !strings.Contains(out.String(), "conformance: 0 violations") {
		t.Fatalf("exit %d\n%s\n%s", code, out.String(), errb.String())
	}
	if code := ExecutorCommand().Run(context.Background(), []string{"bogus"}, &out, &errb); code != 2 {
		t.Fatalf("usage exit %d", code)
	}
}
```

  (The conformance default `Wait` of 5 min applies only to real
  helpers.)

  The stop-hook test lives in `internal/executor/install_test.go` (the
  hook is in package `executor`; it uses Task 7's `TestMain`,
  `startTracked` and survivor check in that package). Steps: make a repo
  and a run with `state.NewRun` (it must be the active run), a recorded
  handle on the fake helper for task 1, and a real `sleep 20` job started
  with `startTracked` for step `task-1/implement` with the run's
  `jobs.RunToken`; call `Install()`, then `jobs.Stop` the job and call
  `jobs.OnStopped(<the stopped record>)`; assert the handle is `Retired`
  and `Released` and that `executortest.Calls` holds `release`.
- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS; check for leftovers.
- [ ] **Step 5:** Write your report.

## Task 12: Graph: remote writer steps

Spec §7.1 "Step mapping", `max_parallel`, exit codes; §3.5 (infra exits,
human after a repeat); §4.6 (resume off on the remote executor). Tier:
strong (graph path).

```spindle-task
id = "12"
files = ["internal/graph/graph.go", "internal/graph/rules.go", "internal/graph/remote.go", "internal/graph/remote_test.go"]
produces = ["graph.DriverFact", "Input.Drivers"]
consumes = ["Config.Executor", "config.ExecutorRemote", "StepRecord.Remote"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/graph/"
risk = ["cross-module-invariant"]
```

**Interfaces:**

```go
// graph.go
// DriverFact is what the engine read about the driver jobs of one running
// remote writer record (jobs started at or after the record started, or
// after the last answer to human/job-<step>).
type DriverFact struct {
	Alive        bool   // a driver job is alive (a requeued one too: emit shows it queued)
	HandoffReady bool   // no driver alive; the latest one exited 0 and report.md exists
	InfraExits   int    // driver jobs that ended with an infrastructure failure
	Stop         string // the latest driver job exited 3: its one-line reason
}

// Input gains
	// Drivers maps a running remote writer step to its driver facts.
	Drivers map[string]DriverFact
```

Decisions:
- `writerStep` (and only it: parent fixes and final fix waves stay local
  agent steps) converts its action when `Cfg.Executor.Kind ==
  config.ExecutorRemote` and the step id starts with `task-`: `Kind` =
  command, `Run` = `fmt.Sprintf("spindle run --step %s --deadline %dm -- spindle executor drive %s", id, agentMinutes, id)`
  (`agentMinutes` = `Deadlines.AgentMinutes`; config rejects 0 with the
  remote executor, Task 4), `Resume` = "". Role, model, effort, template, statuses (the writer
  statuses), reason and inputs stay. Put the conversion in `remote.go` as
  `func (w *walker) remote(a Action) Action`.
- `leaf`: in the in-flight loop, a running record with `Remote` calls
  `w.remoteRunning(sid, r, id, t, it)` instead of `w.wait(sid + ": running")`
  (it still counts as in flight). `remoteRunning`, with `f :=
  w.in.Drivers[sid]`:
  1. `f.Stop != ""`: emit `human/job-<sid>` with reason
     `executor stopped <sid>: <f.Stop>`.
  2. `f.InfraExits >= 2`: emit `human/job-<sid>` with reason
     `<n> infrastructure exits of <sid>` (the command-step wording).
  3. `f.Alive`: emit the drive-phase step. `emit` finds the alive job and
     waits `job <id> running`, or, for a job the driver requeued on exit
     75 (Task 16, `JobState` = queued), adds the queued alert and waits
     `<sid>: queued (<reason>)`; the `queue_minutes` chase applies as for
     any queued job.
  4. `f.HandoffReady`: emit the record-phase step: the converted writer
     step with `Run` = "" and `Reason` = `handoff ready; record it with
     spindle done`.
  5. Else: emit the drive-phase step again (a failed driver re-runs; the
     record and its attempt stay).
  The rebuilt step comes from `w.writerStep(sid, id, t, it, "", r.Reason, r.Inputs)`.
- `max_parallel`: a drive-phase step (case 5 and a first emission) waits
  `<sid>: waits for executor capacity (max_parallel <n>)` when
  `MaxParallel > 0` and the alive drivers (`Drivers` entries with
  `Alive`) plus the drive-phase steps already in `w.ready` reach it.
- `anyInFlight` needs no change: the remote record's kind is agent.
- Default config (`Kind` "" or `shared`) takes none of these paths.

- [ ] **Step 1: Write the failing test** `internal/graph/remote_test.go`:

```go
package graph

import (
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

func remoteInput() Input {
	in := baseInput()
	in.Cfg.Executor = config.Executor{Kind: config.ExecutorRemote, Helper: "/h"}
	in.Drivers = map[string]DriverFact{}
	return in
}

func runningRemote(in *Input) {
	r := running("task-1/implement", model.StepKindAgent)
	r.Role, r.Remote, r.Attempt = model.RoleImplementer, true, 1
	put(in, r)
	setItem(in, "1", state.ItemState{})
}

func TestRemoteWriterIsACommandStep(t *testing.T) {
	d := Decide(remoteInput())
	s := find(t, d, "task-1/implement").Step
	if s.Kind != model.StepKindCommand || s.Role != model.RoleImplementer || s.Resume != "" {
		t.Fatalf("step %+v", s)
	}
	want := "spindle run --step task-1/implement --deadline 30m -- spindle executor drive task-1/implement"
	if s.Run != want {
		t.Fatalf("run = %q", s.Run)
	}
}

func TestRemotePhases(t *testing.T) {
	cases := []struct {
		name string
		fact DriverFact
		id   string // ready step id; "" means a wait line
		wait string
		run  bool
	}{
		{"drive again", DriverFact{}, "task-1/implement", "", true},
		{"handoff", DriverFact{HandoffReady: true}, "task-1/implement", "", false},
		{"queued", DriverFact{Alive: true}, "", "queued (executor: pool full)", false},
		{"stop", DriverFact{Stop: "helper supports 2"}, "human/job-task-1/implement", "", false},
		{"infra", DriverFact{InfraExits: 2}, "human/job-task-1/implement", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := remoteInput()
			runningRemote(&in)
			in.Drivers["task-1/implement"] = c.fact
			if c.fact.Alive { // the driver requeued itself on exit 75
				j := jobAt("j1", "task-1/implement")
				j.QueueReason = "executor: pool full"
				in.Jobs = append(in.Jobs, j)
				in.JobAlive["j1"], in.JobState["j1"] = true, jobs.StateQueued
			}
			d := Decide(in)
			if c.id == "" {
				if len(d.Ready) != 0 || !strings.Contains(strings.Join(d.Waiting, "\n"), c.wait) {
					t.Fatalf("ready %v waiting %v", ids(d.Ready), d.Waiting)
				}
				return
			}
			s := find(t, d, c.id).Step
			if s.Kind == model.StepKindCommand && (s.Run != "") != c.run {
				t.Fatalf("run line %q", s.Run)
			}
		})
	}
}

func TestRemoteMaxParallel(t *testing.T) {
	in := remoteInput()
	in.Plan = mkPlan(leaf("1", "a.go"), leaf("2", "b.go"))
	in.Run.Batches = [][]model.TaskID{{"1", "2"}}
	in.Cfg.Executor.MaxParallel = 1
	d := Decide(in)
	if len(d.Ready) != 1 {
		t.Fatalf("max_parallel 1: ready %v", ids(d.Ready))
	}
}

func TestSharedExecutorUnchanged(t *testing.T) {
	d := Decide(baseInput())
	if s := find(t, d, "task-1/implement").Step; s.Kind != model.StepKindAgent || s.Run != "" {
		t.Fatalf("shared step %+v", s)
	}
}
```

  With max_parallel 1 and two leaves, `Waiting` holds the capacity line
  for the second task (assert it too once you see the exact id order).
- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS (every existing graph test too).
- [ ] **Step 5:** Write your report.

## Task 13: Engine: remote records, integrate on done, driver facts, release after unlock

Spec §7.1 (step mapping, `spindle done` integrates, release events after
the engine lock, run end), §7 (integrate), §3.5. Tier: strong (engine
path).

```spindle-task
id = "13"
files = ["internal/engine/engine.go", "internal/engine/record.go", "internal/engine/output.go", "internal/engine/remote.go", "internal/engine/remote_test.go", "internal/engine/engine_test.go"]
produces = ["engine.ErrIntegrate"]
consumes = ["Store.HandoffDir", "StepRecord.Remote", "Store.EngineLock", "state.EngineLockFile", "state.EngineLockTimeout", "handoff.Integrate", "handoff.DeleteRefs", "handoff.Report", "handoff.Stop", "executor.Retire", "executor.Release", "executor.ReleaseWorkspace", "executor.Current", "executor.Record", "graph.DriverFact", "Input.Drivers", "executortest.MaybeRun"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/engine/"
risk = ["cross-module-invariant", "concurrency"]
```

**Interfaces:**

```go
// ErrIntegrate: the patch of a remote writer step did not integrate. The
// record is archived and the step runs again.
var ErrIntegrate = errors.New("remote patch did not integrate; the step runs again")

// remote.go (unexported)
func (p *pass) driverFacts(all []jobs.Job) map[string]graph.DriverFact
func (p *pass) integrate(rec *state.StepRecord) error
// retire runs executor.Retire on the pass's state (leaves from the plan,
// p.now) and saves; it returns the due releases. Only a marking pass retires.
func (p *pass) retire() ([]executor.Due, error)

// release runs after p.close(): executor.Release on due (force when the
// run has finished), then executor.ReleaseWorkspace for the other runs.
func (p *pass) release(due []executor.Due)
```

Decisions:
- **Lock name and timeout:** `engine.go` drops its `engineLock` and
  `lockTimeout` constants: the engine lock goes through
  `p.store.EngineLock()` (Task 6), and `start.lock` uses
  `state.EngineLockTimeout`.
- **markRunning:** a ready step with kind command and a writer role is a
  remote writer.
  - When `rs.Steps[id]` is running with `Remote`, keep that record (no
    new attempt): set `s.Brief = store.BriefPath(id, rec.Attempt)` and
    `s.Report = <HandoffDir(id, rec.Attempt)>/report.md`.
  - Else it takes the agent path unchanged (item creation, base tree,
    attempt, inputs, brief), with `rec.Kind = model.StepKindAgent`,
    `rec.Remote = true` and a zero `rec.Deadline` (the driver job's own
    deadline governs: `job-<id>/chase`; a record deadline would chase a
    record whose re-driven job is still in time); after `writeBrief`, set `s.Report` to the handoff
    report, create the handoff dir, and leave `s.Workers` at 0 (the remote
    host admits its own jobs).
  - Other command steps keep `s.Workers = p.workerCount()`.
- **facts:** `in.Drivers = p.driverFacts(all)`, one entry per running
  `Remote` record (archived keys skipped). For record `r` at step `id`:
  `since` = `r.Started`, or the `Ended` of a done `human/job-<id>` record
  when later. Its jobs: `j.Step == id` and `!j.Started.Before(since)`
  (one wall clock, as the sweep compares, spec §3.5), in list order.
  `Alive` = any `jobs.Alive` (a requeued driver is alive; the graph shows
  it queued from `JobState`). With none alive, the latest job by
  `Started` decides: exit 0 and `<handoff>/report.md` exists gives
  `HandoffReady`; exit 3 gives `Stop` = the first line of `stop.txt`
  (fallback `driver stopped with exit 3`). `InfraExits` counts the
  finished, not-stopped jobs with an exit other than 0 and 3, plus lost
  jobs.
- **done:** for a record with `Remote`:
  - the default report path is `<HandoffDir(id, attempt)>/report.md`;
  - after the dropped-result check and before the snapshot, call
    `p.integrate(rec)`: `handoff.Integrate(ctx, repo, dir,
    executor.Current(item).Base)` (no current handle: error
    `no executor handle recorded for task <id>`). On error: note
    `remote patch of <id> did not integrate: <err>`, archive the record,
    save, and return `fmt.Errorf("%s: %w: %v", id, ErrIntegrate, err)`.
  - The rest of `done` is unchanged (report validation, scope check,
    promotion, fix-round bookkeeping).
- **output.go:** for a command step with a writer role, print the `model`
  and `effort` lines, then `run` (when set), `brief`, `report`, and
  `done: spindle done <id> --file <report>` with ` (after the job ends)`
  when `Run` is set. Every other step prints exactly as today.
- **Release after unlock.** `runPass`, `Done` and `abandon` (and `Start`
  when it abandons the old run, through `abandon` or the same finish
  path) call `due, err := p.retire()` as the last locked action, then
  `p.close()`, then `p.release(due)`. `p.close()` stays idempotent, so the
  existing `defer p.close()` is safe. `runPass` with `mark` false never
  retires or releases.
  - `runPass` retires and releases **before** its `rs.Finished != nil`
    early return too, so a finished run that is still current keeps
    retrying.
  - `Done` retires on every return path, `ErrResultDropped` and
    `ErrIntegrate` included: a `defer` in the `Done` wrapper, not in
    `p.done`.
  - `p.release` ends with `executor.ReleaseWorkspace(ctx, p.root,
    p.rs.ID, p.now, os.Stderr)`: finished, replaced and abandoned runs are
    never loaded by a pass again, so their failed releases are retried
    here (throttled, Task 9). `Start` calls `ReleaseWorkspace` once after
    it created the new run, with the new run's id as `skipRun`.
- **Item state keeps the handles.** No code path deletes or replaces an
  `rs.Items` entry (checked on `main`: `markRunning` creates it, `Apply`
  and `replanned` change fields in place), so `Handles` survive commit,
  replan and escalation, and `NextKey` never reuses a key. Keep it so: a
  change that resets an item copies `Handles` across.
- **Run end:** `finishRun` also calls `handoff.DeleteRefs(ctx, repo,
  rs.ID)`; an error is a ledger note.

- [ ] **Step 1: Write the failing tests.** In `engine_test.go`'s `TestMain`,
  call `executortest.MaybeRun()` right after `markTestFdsCloseOnExec()`
  (it fires only on a verb argument, so the supervisor re-exec still
  works). Clock: `driverFacts` compares real job start times with
  records stamped by the test clock, so `remoteEnv` sets
  `e.clock = time.Now().UTC().Add(-time.Hour)`; the records then always
  start before the real jobs.
  Then `internal/engine/remote_test.go` (it simulates the driver; the
  driver package is in the same batch, so it is not imported):

```go
package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor"
	"github.com/stanlrt/spindle/internal/executor/executortest"
	"github.com/stanlrt/spindle/internal/handoff"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// remoteEnv starts a quick run with the remote executor on the fake helper.
func remoteEnv(t *testing.T) (*env, string) {
	e := newEnv(t)
	e.clock = time.Now().UTC().Add(-time.Hour)
	e.write(".spindle/spindle.toml", "[executor]\nkind = \"remote\"\nhelper = \""+os.Args[0]+"\"\n")
	fakeDir := t.TempDir()
	t.Setenv(executortest.EnvDir, fakeDir)
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		t.Fatal(err)
	}
	return e, fakeDir
}

// drivePast advances the run to the remote implement step.
func (e *env) drivePast(t *testing.T) model.Step {
	t.Helper()
	for i := 0; i < 10; i++ {
		d := e.next()
		for _, a := range d.Ready {
			if a.Step.ID == "task-1/implement" {
				return a.Step
			}
		}
		e.advanceNonWriter(d) // finish size-check and other pre-writer steps as the golden tests do
	}
	t.Fatal("task-1/implement never became ready")
	return model.Step{}
}

// handoffFor writes what a driver that exited 0 leaves: a recorded handle
// with its base, and patch.diff, report.md and base in the handoff dir.
func (e *env) handoffFor(t *testing.T, s model.Step, content string) string {
	t.Helper()
	st, rs := e.rs()
	rec := rs.Steps[s.ID]
	ctx := t.Context()
	repo := e.repo()
	sha, err := handoff.PrepareBase(ctx, repo, rec.BaseTree, handoff.ScratchRef(rs.ID, "1"), filepath.Join(t.TempDir(), "b.bundle"))
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.Record(st, "1", state.ExecHandle{Key: rs.ID + "/1/0", Handle: "h1", Helper: os.Args[0], Base: sha, Acquired: time.Now()}); err != nil {
		t.Fatal(err)
	}
	dir := st.HandoffDir(s.ID, rec.Attempt)
	os.MkdirAll(dir, 0o755)
	e.write("a.txt", content)
	e.git("add", "-N", "a.txt")
	patch := e.git("diff", "--binary", "--", "a.txt")
	e.git("rm", "-q", "--cached", "a.txt")
	os.Remove(filepath.Join(e.root, "a.txt"))
	os.WriteFile(filepath.Join(dir, handoff.Patch), []byte(patch+"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, handoff.Report), []byte("+++\n"+writerDone+"+++\n"), 0o644)
	os.WriteFile(filepath.Join(dir, handoff.BaseFile), []byte(sha+"\n"), 0o644)
	return sha
}

func TestRemoteWriterRound(t *testing.T) {
	e, fakeDir := remoteEnv(t)
	s := e.drivePast(t)
	if s.Kind != model.StepKindCommand || !strings.Contains(s.Run, "spindle executor drive task-1/implement") ||
		!strings.Contains(s.Run, "--deadline 30m") || !strings.Contains(s.Report, "handoff") {
		t.Fatalf("step %+v", s)
	}
	_, rs := e.rs()
	if r := rs.Steps[s.ID]; r == nil || !r.Remote || r.Kind != model.StepKindAgent || r.State != state.StepRunning {
		t.Fatalf("record %+v", r)
	}
	e.handoffFor(t, s, "remote\n")
	e.runCmd(s.ID, "exit 0") // the driver job
	d := e.next()
	again := e.step(d, s.ID)
	if again.Run != "" || !strings.Contains(again.Reason, "handoff ready") {
		t.Fatalf("record phase %+v", again)
	}
	_, rs = e.rs()
	if rs.Steps[s.ID].Attempt != 1 {
		t.Fatal("re-emission must keep the attempt")
	}
	e.mustDone(s.ID, "", DoneOpts{})
	if b, _ := os.ReadFile(filepath.Join(e.root, "a.txt")); string(b) != "remote\n" {
		t.Fatalf("a.txt = %q", b)
	}
	// Run end releases the handle after the lock.
	if _, err := e.start(e.quickPlan(), true, true); err != nil {
		t.Fatal(err)
	}
	old, _ := state.Open(e.root, rs.ID).Load()
	if h := old.Items["1"].Handles[0]; !h.Retired || !h.Released {
		t.Fatalf("handle after run end %+v", h)
	}
	if !strings.Contains(strings.Join(executortest.Calls(fakeDir), " "), "release") {
		t.Fatal("helper release not called")
	}
	if out := e.git("for-each-ref", "refs/spindle/"+rs.ID+"/"); out != "" {
		t.Fatalf("scratch refs left: %s", out)
	}
}

func TestRemoteIntegrateRefusesWrongBase(t *testing.T) {
	e, _ := remoteEnv(t)
	s := e.drivePast(t)
	e.handoffFor(t, s, "remote\n")
	st, rs := e.rs()
	os.WriteFile(filepath.Join(st.HandoffDir(s.ID, rs.Steps[s.ID].Attempt), handoff.BaseFile), []byte(strings.Repeat("0", 40)), 0o644)
	e.runCmd(s.ID, "exit 0")
	e.next()
	if err := e.done(s.ID, "", DoneOpts{}); !errors.Is(err, ErrIntegrate) {
		t.Fatalf("done: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("the tree must not change")
	}
	d := e.next()
	if s2 := e.step(d, s.ID); s2.Run == "" {
		t.Fatalf("the step must drive again: %+v", s2)
	}
}

// C1: a release that fails at run end is retried by a later start.
func TestRemoteFailedReleaseRetriedLater(t *testing.T) {
	e, fakeDir := remoteEnv(t)
	s := e.drivePast(t)
	e.handoffFor(t, s, "remote\n")
	_, rs := e.rs()
	t.Setenv(executortest.EnvMode, "fail-release")
	if _, err := e.start(e.quickPlan(), true, true); err != nil { // run end: release fails
		t.Fatal(err)
	}
	old, _ := state.Open(e.root, rs.ID).Load()
	if h := old.Items["1"].Handles[0]; !h.Retired || h.Released || h.ReleaseErr == "" {
		t.Fatalf("after failed release %+v", h)
	}
	t.Setenv(executortest.EnvMode, "")
	e.clock = e.clock.Add(10 * time.Minute) // past the 5-minute throttle
	if _, err := e.start(e.quickPlan(), true, true); err != nil {
		t.Fatal(err)
	}
	old, _ = state.Open(e.root, rs.ID).Load()
	if h := old.Items["1"].Handles[0]; !h.Released {
		t.Fatalf("the later start did not release %+v", h)
	}
	if n := strings.Count(strings.Join(executortest.Calls(fakeDir), " "), "release"); n < 2 {
		t.Fatalf("release calls %d", n)
	}
}

func TestRemoteDriverFailuresAskHuman(t *testing.T) {
	e, _ := remoteEnv(t)
	s := e.drivePast(t)
	e.runCmd(s.ID, "exit 1")
	if again := e.step(e.next(), s.ID); again.Run == "" {
		t.Fatal("one infrastructure exit re-drives")
	}
	e.runCmd(s.ID, "exit 1")
	e.step(e.next(), "human/job-"+s.ID)

	e2, _ := remoteEnv(t)
	s2 := e2.drivePast(t)
	st, rs := e2.rs()
	dir := st.HandoffDir(s2.ID, rs.Steps[s2.ID].Attempt)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, handoff.Stop), []byte("helper supports versions: 2\n"), 0o644)
	e2.runCmd(s2.ID, "exit 3")
	h := e2.step(e2.next(), "human/job-"+s2.ID)
	if !strings.Contains(h.Reason, "helper supports versions: 2") {
		t.Fatalf("reason %q", h.Reason)
	}
}
```

  `e.repo()` (a `*gitx.Repo` for `e.root`) and `e.advanceNonWriter(d)`
  (complete each ready non-writer step the way the quick golden test
  does: auto steps run inside `next`; command steps through `runCmd`;
  agent steps through `agentDone`) are small helpers you add in this
  file. Existing goldens and stall fixtures must pass unchanged.
- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command — expect PASS; check for leftovers.
- [ ] **Step 5:** Write your report.

## Task 14: Reference helper `spindle-exec-ssh`

Spec §7.1 (a reference helper, a pool of SSH hosts, ships as a sample, not
part of core). Tier: mid.

```spindle-task
id = "14"
files = ["examples/spindle-exec-ssh/main.go", "examples/spindle-exec-ssh/pool.go", "examples/spindle-exec-ssh/remote.go", "examples/spindle-exec-ssh/main_test.go", "examples/spindle-exec-ssh/README.md"]
produces = ["spindle-exec-ssh"]
consumes = ["drive.Conformance", "drive.Violation", "drive.ConformOpts"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./examples/spindle-exec-ssh/"
risk = ["process-control", "security"]
```

**Interfaces:** a `main` package (unix build tag on every file),
self-contained: it imports only the stdlib, so a user can copy the
directory out of the repo. Only its test imports `internal/executor/drive`
and `internal/jobs`.

```go
// run dispatches one verb and returns the exit code. Tests call it directly.
func run(verb string, stdin io.Reader, stdout, stderr io.Writer, env func(string) string) int
```

Configuration (environment variables, all documented in the README):

| Variable | Default | Meaning |
|---|---|---|
| `SPINDLE_EXEC_SSH_HOSTS` | (required) | comma-separated `[user@]host` list; one lease per host |
| `SPINDLE_EXEC_SSH_STATE` | `$XDG_STATE_HOME/spindle-exec-ssh`, else `~/.local/state/spindle-exec-ssh` | lease directory |
| `SPINDLE_EXEC_SSH_ROOT` | `/tmp/spindle-exec` | remote work root |
| `SPINDLE_EXEC_SSH_SSH` / `_SCP` | `ssh` / `scp` | the programs it runs |
| `SPINDLE_EXEC_SSH_SPINDLE` | `spindle` | the spindle command on the host |

Decisions:
- Protocol version: `SPINDLE_EXECUTOR_VERSION` other than `1` prints
  `spindle-exec-ssh: supported protocol versions: 1` to stderr, exit 3.
- Leases: one JSON file per host in the state dir (`{"key", "handle",
  "base"}`), changed only under an exclusive `syscall.Flock` on
  `<state>/lock`. `acquire` returns the lease whose key matches; else it
  takes the first free host; none free: exit 75 with
  `{"error":{"message":"all <n> hosts are busy"}}`. The handle is 16 random
  hex chars. `acquire` runs `mkdir -p <root>/<handle>` and
  `<spindle> version` on the host and replies its output as `spindle`.
- Input checks before any remote command is built: the handle matches
  `^[0-9a-f]{16}$` and each `env` key matches `^[A-Za-z_][A-Za-z0-9_]*$`;
  else exit 1 with an error object. (The handle goes into `rm -rf`; keys
  go unquoted into `K='v'`.)
- Remote layout `<root>/<handle>/`: `base.bundle`, `brief.md`,
  `report.md`, `env` (mode 0600, only while the run starts), `work/`,
  `run.log`, `pid`, `exit`.
- `run`: a live `pid` (the `kill -0` check) is a no-op. Else `scp` the
  bundle and the brief; write the env file through `ssh` stdin
  (`umask 077; cat > <root>/<h>/env`), one `export K='v'` line per entry
  plus `SPINDLE_BRIEF` and `SPINDLE_REPORT`. **Env values never appear in
  any argv**, local or remote (`pass_env` carries secrets). Then one `ssh`
  command: reset `work` (`rm -rf work; git init -q work; git -C work
  fetch -q ../base.bundle 'refs/*:refs/spindle-base/*'; git -C work
  checkout -q <sha>`), remove `exit` and `report.md`, and start the argv
  detached, with `cd work` first:
  `setsid sh -c '. ../env; rm -f ../env; timeout --foreground -k 10
  <seconds to deadline> <argv>; echo $? > ../exit' > ../run.log 2>&1
  < /dev/null & echo $! > ../pid`. `--foreground` keeps `timeout` and the
  agent in the `setsid` process group, so `release` stops them all. Every
  word is single-quoted (`'` becomes `'\''`). A deadline already past
  fails `run` (exit 1).
- `status`: no remote dir or no lease: `lost`. `exit` present: `done`
  (0) or `failed` with the exit. Live `pid`: `running`. Else `lost`.
- `fetch`: `ssh` runs `cd work && git add -A && git diff --binary
  --cached <sha>`; stdout becomes `dest/patch.diff`. `scp` copies
  `report.md` when the host has it. The reply echoes the lease's base.
- `release`: unknown handle: exit 0. Else `ssh` runs
  `kill -TERM -- -$(cat pid)` when that pid is alive (the remote process
  group the helper recorded), then `rm -rf <root>/<h>`; then it deletes
  the lease.
- `ssh` runs as `<ssh> -o BatchMode=yes <host> -- <command>`; `scp` as
  `<scp> -q -o BatchMode=yes <src> <host>:<dst>`. No connection sharing
  (no `ControlMaster`/`ControlPersist`), so the helper leaves no local
  process behind.
- Requirements on a host (README): a POSIX shell, `git`, `setsid`,
  `timeout`, the same spindle version as the driver, and the harness CLI
  with its credentials.

- [ ] **Step 1: Write the failing test** `examples/spindle-exec-ssh/main_test.go`.
  The fakes run every "remote" command locally; the test binary is also
  the helper:

```go
//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/executor/drive"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/testutil"
)

func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()
	if os.Getenv("SPINDLE_EXEC_SSH_AS_HELPER") == "1" {
		os.Exit(run(os.Args[1], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	code := m.Run()
	if left := survivors(); len(left) > 0 {
		os.Stderr.WriteString("leftover remote processes: " + strings.Join(left, ", ") + "\n")
		code = 1
	}
	os.Exit(code)
}

// procs holds every "remote" process a test recorded: pid and start token.
var procs [][2]string

// track records pid (read from a pid file the remote run wrote) for the
// survivor check and registers a cleanup kill by pid and start token.
func track(t *testing.T, pidFile string) (int, string) {
	t.Helper()
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	start := jobs.ProcStart(pid)
	procs = append(procs, [2]string{strconv.Itoa(pid), start})
	t.Cleanup(func() {
		if pid > 0 && jobs.PIDAlive(pid, start) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return pid, start
}

// survivors kills, by recorded pid and start token, every recorded process
// still alive, and names them. Release deletes the remote dir, so the pid
// files are gone by then: the list is kept here.
func survivors() []string {
	var left []string
	for _, p := range procs {
		pid, _ := strconv.Atoi(p[0])
		if pid > 0 && jobs.PIDAlive(pid, p[1]) {
			left = append(left, p[0])
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	return left
}

// fakes writes fake ssh, scp and spindle programs and returns the env.
func fakes(t *testing.T, hosts string) []string {
	t.Helper()
	testutil.GitEnv(t)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	bin, root := t.TempDir(), t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(bin, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// The fake ssh logs its argv, so the test can check that no secret is in it.
	ssh := write("ssh", `echo "$*" >> "$(dirname "$0")/ssh.log"
while [ "$1" != "--" ]; do shift; done; shift; exec sh -c "$*"`+"\n")
	scp := write("scp", `while [ "${1#-}" != "$1" ]; do [ "$1" = -o ] && shift; shift; done
src=$1; dst=$2; cp "${src#*:}" "${dst#*:}"`+"\n")
	spindle := write("spindle", `echo v-test`+"\n")
	return []string{"SPINDLE_EXEC_SSH_AS_HELPER=1", "SPINDLE_EXEC_SSH_HOSTS=" + hosts,
		"SPINDLE_EXEC_SSH_STATE=" + t.TempDir(), "SPINDLE_EXEC_SSH_ROOT=" + root,
		"SPINDLE_EXEC_SSH_SSH=" + ssh, "SPINDLE_EXEC_SSH_SCP=" + scp, "SPINDLE_EXEC_SSH_SPINDLE=" + spindle}
}

func call(t *testing.T, env []string, verb, req string) (int, string) {
	t.Helper()
	get := func(k string) string {
		for _, kv := range env {
			if strings.HasPrefix(kv, k+"=") {
				return strings.TrimPrefix(kv, k+"=")
			}
		}
		if k == "SPINDLE_EXECUTOR_VERSION" {
			return "1"
		}
		return os.Getenv(k)
	}
	var out, errb bytes.Buffer
	code := run(verb, strings.NewReader(req), &out, &errb, get)
	return code, out.String()
}

func TestConformanceWithFakeSSH(t *testing.T) {
	env := fakes(t, "hostA,hostB")
	vs, err := drive.Conformance(context.Background(), os.Args[0],
		drive.ConformOpts{Poll: 50 * time.Millisecond, Wait: 25 * time.Second, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 0 {
		t.Fatalf("violations: %+v", vs)
	}
}

func TestCapacity(t *testing.T) {
	env := fakes(t, "hostA")
	if code, out := call(t, env, "acquire", `{"key":"r/1/0","run":"r","task":"1"}`); code != 0 || !strings.Contains(out, "v-test") {
		t.Fatalf("first acquire %d %s", code, out)
	}
	code, out := call(t, env, "acquire", `{"key":"r/2/0","run":"r","task":"2"}`)
	var e struct {
		Error struct{ Message string } `json:"error"`
	}
	json.Unmarshal([]byte(out), &e)
	if code != 75 || !strings.Contains(e.Error.Message, "busy") {
		t.Fatalf("second acquire %d %s", code, out)
	}
}

func TestReleaseStopsTheRemoteRun(t *testing.T) {
	env := fakes(t, "hostA")
	_, out := call(t, env, "acquire", `{"key":"r/1/0","run":"r","task":"1"}`)
	var a struct{ Handle string }
	json.Unmarshal([]byte(out), &a)
	// a base repo and bundle, as the driver would send
	repo := t.TempDir()
	testutil.RunGit(t, repo, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(repo, "f"), []byte("x\n"), 0o644)
	testutil.RunGit(t, repo, "add", "-A")
	testutil.RunGit(t, repo, "commit", "-q", "-m", "i")
	sha := testutil.RunGit(t, repo, "rev-parse", "HEAD")
	testutil.RunGit(t, repo, "update-ref", "refs/spindle/r/task-1", sha)
	bundle := filepath.Join(t.TempDir(), "b.bundle")
	testutil.RunGit(t, repo, "bundle", "create", bundle, "refs/spindle/r/task-1")
	brief := filepath.Join(t.TempDir(), "brief.md")
	os.WriteFile(brief, []byte("b\n"), 0o644)
	req, _ := json.Marshal(map[string]any{"handle": a.Handle, "base": map[string]string{"sha": sha, "bundle": bundle},
		"brief": brief, "argv": []string{"sh", "-c", `echo $$ > ../child.pid; echo "$TOKEN" > ../token; exec sleep 20`},
		"env": map[string]string{"TOKEN": "s3cret"},
		"deadline": time.Now().Add(time.Minute).UTC().Format(time.RFC3339)})
	if code, out := call(t, env, "run", string(req)); code != 0 {
		t.Fatalf("run %d %s", code, out)
	}
	root := strings.TrimPrefix(env[3], "SPINDLE_EXEC_SSH_ROOT=")
	dir := filepath.Join(root, a.Handle)
	waitFile := func(f string) {
		for i := 0; i < 100; i++ {
			if b, _ := os.ReadFile(f); len(b) > 0 {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("%s never written", f)
	}
	waitFile(filepath.Join(dir, "child.pid"))
	waitFile(filepath.Join(dir, "token"))
	leader, leaderStart := track(t, filepath.Join(dir, "pid"))
	child, childStart := track(t, filepath.Join(dir, "child.pid")) // the agent, under timeout
	if b, _ := os.ReadFile(filepath.Join(dir, "token")); strings.TrimSpace(string(b)) != "s3cret" {
		t.Fatalf("the remote run did not get the env value: %q", b)
	}
	sshLog := strings.TrimPrefix(env[4], "SPINDLE_EXEC_SSH_SSH=") + ".log"
	if b, _ := os.ReadFile(sshLog); strings.Contains(string(b), "s3cret") {
		t.Fatal("an env value appeared in the ssh argv")
	}
	if _, out := call(t, env, "status", `{"handle":"`+a.Handle+`"}`); !strings.Contains(out, "running") {
		t.Fatalf("status %s", out)
	}
	if code, _ := call(t, env, "release", `{"handle":"`+a.Handle+`"}`); code != 0 {
		t.Fatal("release")
	}
	deadline := time.Now().Add(5 * time.Second)
	for (jobs.PIDAlive(leader, leaderStart) || jobs.PIDAlive(child, childStart)) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if jobs.PIDAlive(child, childStart) {
		t.Fatal("release left the remote agent alive")
	}
	if code, _ := call(t, env, "run", `{"handle":"../x"}`); code != 1 {
		t.Fatal("a handle that is not 16 hex chars must be refused")
	}
	if code, out := call(t, env, "status", `{"handle":"`+a.Handle+`"}`); code != 0 || !strings.Contains(out, "lost") {
		t.Fatalf("status after release %d %s", code, out)
	}
}
```

  (The pid file holds the `setsid` leader's pid, which is also its
  process group id; `child.pid` is the agent under `timeout --foreground`.
  The 20-second `sleep` stays within the framing's 30 s cap. The ssh log
  path is the fake ssh path plus `.log`, as `fakes` writes it.)
- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement, then write the
  README: purpose (a sample, not part of core), host requirements, the
  configuration table, the `[executor]` lines to set
  (`kind = "remote"`, `helper = "/abs/path/spindle-exec-ssh"`), how to
  build it (`go build -o <dir>/spindle-exec-ssh ./examples/spindle-exec-ssh`),
  how to check it (`spindle executor test /abs/path/spindle-exec-ssh`), and
  its limits (one run per host; Linux hosts; no secrets beyond
  `pass_env`), and that env values travel only in a 0600 file, never in
  an argv. The README names no cloud or product.
- [ ] **Step 4:** Run the task's test command — expect PASS; check for
  leftovers (`ps` for `sleep`).
- [ ] **Step 5:** Write your report.

## Task 15: Docs for helper authors

Spec §7.1. Tier: fast.

```spindle-task
id = "15"
files = ["docs/executor-helpers.md", "README.md"]
consumes = ["drive.Conformance"]
test = "grep -q 'spindle executor test' docs/executor-helpers.md && grep -q 'SPINDLE_REPORT' docs/executor-helpers.md && grep -q 'executor-helpers.md' README.md"
risk = []
```

**Interfaces:** none.

Decisions: `docs/executor-helpers.md`, at most 200 lines, present tense,
names no cloud, product or stack. It mirrors spec §7.1 (what a helper
owns, `[executor]` keys, calling convention, exit codes, verbs table with
bounds, idempotency, host requirements) plus: what the remote run sees
(the checkout of `base.sha` fetched from the bundle with `refs/*`,
`$SPINDLE_BRIEF`, `$SPINDLE_REPORT` outside the checkout, the deadline to
enforce remotely, `fetch` including new files); that `pass_env` values go
to whatever helper the effective config names, a repo file included
(same trust as repo gates); that `n` in the acquire key counts retired and
lost handles (Open readings, reading 3); that the key may be acquired
again only to release it (reading 6); the check names of `spindle executor
test` (Task 11); and a pointer to `examples/spindle-exec-ssh/`.

`README.md`: one line under the existing docs or usage section linking
`docs/executor-helpers.md`.

- [ ] **Step 1:** Write the files. **Step 2:** Run the task's test command
  — expect exit 0. **Step 3:** Write your report.

## Task 16: Jobs: re-queue a running job

Spec §7.1 (exit 75: "the step is queued with the helper's message as its
reason, as admission queues jobs"), §3.5 (queue time does not count
against the deadline). Tier: strong (jobs path).

```spindle-task
id = "16"
files = ["internal/jobs/jobs.go", "internal/jobs/requeue_test.go"]
produces = ["jobs.Requeue", "jobs.Admitted", "Job.Requeued"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Requeue|Admitted|State' ./internal/jobs/"
risk = ["process-control", "concurrency"]
```

**Interfaces:**

```go
// Job gains
	// Requeued is set while a running job waits for capacity it asked for
	// itself (Requeue); State reports it as queued.
	Requeued bool `json:"requeued,omitempty"`

// Requeue marks the running job id as queued, as one locked update:
// Requeued = true, QueuedAt = now, QueueReason = reason. A repeated call
// keeps the first QueuedAt and replaces the reason. An ended job is left
// alone (no error).
func Requeue(jobsDir, id, reason string) error

// Admitted ends a Requeue, as one locked update: Requeued = false,
// QueueReason = "", Deadline = now + Budget (queue time does not use the
// budget up). It returns the updated record. A job that is not requeued
// keeps its deadline and is returned as it is.
func Admitted(jobsDir, id string) (Job, error)
```

Decisions:
- `State`: add `case job.Requeued: return StateQueued` after the
  `StateLost` case and before `StateDeadlineMissed`. A requeued job is
  alive (its processes run), so the sweep, `Alive`, `done`'s live-job
  check and `spindle stop` treat it as before.
- The existing queue display then applies unchanged: graph `emit` shows
  `<step>: queued (<reason>)` with the queued alert, the `queue_minutes`
  chase reads `QueuedAt`, and `spindle jobs` prints the reason.
- Admission's own `QueuedAt` (set before the child starts) does not
  change meaning: `Requeued` alone marks the post-start queue, because
  admission never clears `QueuedAt`.
- Both functions use the existing locked `update`. Neither signals a
  process.

- [ ] **Step 1: Write the failing test** `internal/jobs/requeue_test.go`:

```go
package jobs

import (
	"testing"
	"time"
)

func TestStateRequeued(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Minute)
	j := Job{PID: 1, ChildStart: "x", Requeued: true, QueuedAt: &past, Deadline: past}
	// supervisorAlive/childAlive read real pids: use this test process.
	j.SupervisorPID, j.SupervisorStart = selfPID(), ProcStart(selfPID())
	if got := State(j, now); got != StateQueued {
		t.Fatalf("State = %q, want queued (not deadline missed)", got)
	}
	j.Requeued = false
	if got := State(j, now); got != StateDeadlineMissed {
		t.Fatalf("State = %q", got)
	}
}

func TestRequeueAndAdmitted(t *testing.T) {
	dir := t.TempDir()
	job, err := createRecord(dir, func(id string) Job {
		return Job{ID: id, Budget: 30 * time.Minute, Deadline: time.Now().Add(time.Minute), Log: dir + "/" + id + ".log"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := Requeue(dir, job.ID, "pool full"); err != nil {
		t.Fatal(err)
	}
	first, _ := readRecord(dir, job.ID)
	if !first.Requeued || first.QueueReason != "pool full" || first.QueuedAt == nil {
		t.Fatalf("after Requeue %+v", first)
	}
	if err := Requeue(dir, job.ID, "still full"); err != nil {
		t.Fatal(err)
	}
	again, _ := readRecord(dir, job.ID)
	if !again.QueuedAt.Equal(*first.QueuedAt) || again.QueueReason != "still full" {
		t.Fatalf("repeat Requeue %+v", again)
	}
	got, err := Admitted(dir, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Requeued || got.QueueReason != "" || time.Until(got.Deadline) < 29*time.Minute {
		t.Fatalf("after Admitted %+v", got)
	}
}
```

  (`selfPID` is `os.Getpid`; write it inline. The test spawns nothing.)
- [ ] **Step 2:** Run — expect FAIL. **Step 3:** Implement. **Step 4:** Run
  the task's test command, then the whole package once
  (`GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/`)
  — expect PASS; check for leftovers as the framing says.
- [ ] **Step 5:** Write your report.

## Open readings

Readings of points the spec leaves open. Each is the reversible default;
the controller queues a user decision only if one proves wrong.

1. **Names this plan assumes from claude-code-min and seams** (checked by
   the plan review against ccmin HEAD 372ab21 and the seams plan; verify
   on `main` before dispatch): `Config.Resolve(role, paths, rung)
   Resolved` (seams Task 8); `config.HarnessCaps` with per-key decoding
   and `Config.Capabilities` (claude-code-min Task 2, seams Task 8);
   `Config.Harness`; `internal/harness` with `harness.Install` and the
   `claudecode` import (seams Task 7); `jobs.RunBounded`
   (claude-code-min); `jobs.IdleAfter` / `OnIdle` (the driver's poll
   lines are its output); `state.Schema` (unchanged here);
   `templates.Get`; `testutil.GitEnv` / `RunGit`; `cli.Command.Run`.
2. **Writer step as a command step.** The emitted step has kind
   `command`; its record has kind `agent` plus `Remote = true`, because
   the record stands in for an agent (brief, report, tier, rounds,
   scope). This keeps `done`, the dropped-result check, `anyInFlight` and
   the leaf rules unchanged. Between the driver's exit and `spindle done`,
   `next` shows the step as ready without a `run:` line and with the
   reason `handoff ready; record it with spindle done`, so the stop hook
   keeps the controller from idling. The R1 controller skill needs the
   matching line (follow-up under "Collisions").
3. **"The sweep of an ended or lost driver job" releases the handle.**
   Read literally, every fix round would lose its handle, since every
   round ends a driver job; that contradicts "a fix round calls `run`
   again on the same handle". Reading: a driver job that ended without
   exit 0 (failure, stop, lost) retires the handle; a driver that exited
   0 keeps it for the next round. The handle records the driver job that
   last used it (`Job`), because a driver job starts before its own
   acquire. `n` counts retired and lost entries, not only released ones,
   so a failed release never hands the same doomed handle back
   (`docs/executor-helpers.md` states this deviation from the spec's
   wording).
4. **"Task failure" release event.** Spindle has no terminal failed state
   for a task (a cap hit asks the human, who may continue). Reading: the
   task's failure is its removal from the plan (replan drop or split);
   a task that waits for a human keeps its handle. Run end
   (finish, abandon, replacement) releases every handle.
5. **Exit 75 queueing** (controller decision). The driver re-queues its
   own job through `jobs.Requeue` (Task 16), so `next`, `spindle jobs`,
   the queued alert and the `queue_minutes` chase show it as admission
   shows a queued job. `jobs.Admitted` restarts the job's deadline after
   the acquire, and the remote deadline is computed at `run` time and is
   never in the past, so queue time never shortens the agent's time.
6. **A key acquired but not recorded** (controller decision). The driver
   records the key in item state before `acquire`. A driver that dies
   during or right after `acquire` leaves an entry with a key and no
   handle; once its job is gone, `Retire` marks it and `Release` calls
   `acquire` again with the same key (idempotent, bound 2 min) to learn
   the handle, then `release`. A helper that never saw the key may
   provision a host only to release it; exit 75 there means it holds
   nothing, and the entry counts as released.
7. **Remote brief and report location.** `brief` is a local path. The
   driver writes a self-contained remote brief (role template, the local
   brief, the inputs inlined, the last 64 KiB of each) and the helper
   exposes the remote copies through `SPINDLE_BRIEF` and
   `SPINDLE_REPORT`. The headless prompt names those variables. The
   conformance argv writes no report, so the conformance test does not
   require one; the driver treats a missing report as an infrastructure
   failure.
8. **Driver exit codes** (table under "Protocol constants"). `jobs`'
   infrastructure-exit list does not change: the engine counts driver
   exits itself, per running remote record.
9. **Integrate without `--3way`.** Spec §7 says `git apply --3way`. A
   three-way apply writes conflict markers into the shared tree and also
   writes the index. The base is exactly the tree the step started from
   and the file mutex keeps other tasks off the task's files, so a plain
   `git apply` after `git apply --check` is exact and leaves the tree
   untouched on failure. A refused patch archives the record and the step
   runs again with the same handle. `spindle integrate <task>` and
   `spindle handoff-out` (§3.1) stay unbuilt: `done` integrates, and the
   worktree executor needs the standalone commands.
10. **Advisor rung on the remote executor.** The headless argv has no
    advisor setting; the advisor rung runs the base model without it
    (the driver logs one line). The advisor capability is off by default.
11. **Only task writers run remotely.** `parent-<id>/fix-1` and final fix
    waves stay local agent steps (§7.1 names only `task-<id>/implement`
    and `task-<id>/fix-<n>`).
12. **Retries.** `status` gets two retries and `fetch` one before the
    driver exits with an infrastructure failure (both verbs are
    idempotent). A failed release is retried by later passes at most once
    per 5 minutes per handle (forced at run end and in `spindle stop`),
    with a ledger note only when the error changes; finished, replaced
    and abandoned runs are retried through `ReleaseWorkspace` on every
    marking pass and `start`.
13. **Remote records carry no record deadline.** The driver job's
    deadline (`agent_minutes`, from `--deadline` in the run line, restarted
    by `jobs.Admitted`) is the chase clock.

Nothing in §7.1 is unimplementable. Two points needed a reading rather
than a literal build: release on "the sweep of an ended driver job"
conflicts with keeping the handle across fix rounds (reading 3), and
"queued as admission queues jobs" needed a jobs function for a job whose
child already runs (reading 5, Task 16).
