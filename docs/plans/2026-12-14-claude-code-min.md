# claude-code-min Implementation Plan

> **For agentic workers:** this plan is executed task by task by a controller
> (the fork flow, roadmap row 1b). Implementers never commit; the controller
> commits after review. Steps use checkbox (`- [ ]`) syntax for tracking.

```spindle-run
type = "feat"
slug = "claude-code-min"
```

**Goal:** A user installs spindle from source and runs a plan end to end in
Claude Code: templates and skills exist, hooks enforce the stop and question
rules, the statusline shows the run, `doctor` warns about the legacy plugin,
runs carry a state schema, briefs carry the nested-search rule, and an idle
job raises an alert that names what it waits on.

**Spec:** `docs/specs/2026-12-13-spindle-design.md` §3.1, §3.2, §3.5, §3.6
(invariant 7), §3.9 (status file, statusline), §4.5 (risk tags), §5.1, §5.2,
§5.6, §9, §10.2. Roadmap: `docs/plans/2026-12-14-roadmap-to-ready.md` row 1b,
§4 rules, §5 cuts, §8, user decisions. Read the sections a task names first.

**Architecture:** Engine changes stay small and additive: a `schema` field
in run state, an idle watcher in the job supervisor, an `idle` alert kind in
the graph and the status file. Claude Code specifics live in
`internal/harness/claudecode` and in plugin files at the repo root
(`.claude-plugin/`, `hooks/`, `bin/`). Templates are embedded in the binary
(`templates/`, `spindle template <name>`), so `next` output and the goldens do
not change. Skills live in `skills/` and name no harness.

**Tech stack:** Go 1.27, stdlib plus `github.com/BurntSushi/toml` (already
required). Bash for hook scripts and `install.sh`. No new dependency.

**Plan style:** this plan carries real test code and exact signatures (the
caller's rule for this PR). Template and skill text is specified by required
sections and rules, not written out; the Go tests pin the parts code relies on.

## Global constraints

Every task's requirements include this section.

- Repo: `/home/stan/Repos/System/spindle` (absolute path; `cd` there in each
  command). Branch: the PR branch the controller creates from `main` after
  engine-core merges.
- Start every shell command with `export PATH=/home/stan/.local/go/bin:$PATH`.
- **Go load rule:** run every go command as
  `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go <cmd>`, scoped to the
  packages your task changes (`GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/<pkg>/`). Never
  `go test ./...`. Slow commands run in the background.
  `bash scripts/check.sh` takes that lock itself: never wrap it in another
  flock. Only the controller runs `check.sh`, once per batch, on a scratch
  worktree of HEAD (roadmap §4 rule 5).
- Implementers do not build or test `./cmd/spindle/`; tasks add one-line
  files there in parallel. The controller runs
  `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go build ./cmd/spindle/`
  after each batch.
- Commands: a command's logic lives in its package as
  `func <Name>Command() cli.Command`; `cmd/spindle/cmd_<name>.go` holds only
  `func init() { cli.Register(<pkg>.<Name>Command()) }` (or one `Install()`
  call, as `cmd_admit.go` does).
- Workspace paths come from `internal/workspace` or `internal/state`. No other
  package spells `.spindle` as a literal.
- No git writes (`add`, `commit`, `stash`, `checkout`, `reset`). Write only
  the files your task lists; need another file: stop and report.
- Processes: long commands in the background; stop only a process you
  started, by its recorded PID; never `pkill`, `killall` or a pattern kill;
  no watchers, dev servers or gopls left running; stop every background shell
  before you report.
- **Process-test rules** (`.superpowers/sdd/framing.md`), for every test that
  spawns a process: TestMain calls `jobs.MarkCloseOnExec()` before spawning
  (the `jobs` and `engine` packages already mark fds close-on-exec; a new
  package that spawns adds its own TestMain); no test or production code
  ever signals a pid or pgid `<= 1` (reuse `signalGroup`'s guard and the
  start-token check); sleeps in tests last at most 30 s; every spawned
  process records its PID and `t.Cleanup` kills it by that PID; TestMain
  fails if a recorded process is still alive after `m.Run`; after the run,
  check `/proc/*/fd` holders of `/tmp/go-heavy.lock` and `ps` for `sleep`,
  `flock`, `__supervise` and `*.test`. Lock tests use a `t.TempDir()` file,
  never `/tmp/go-heavy.lock`.
- Tests never read or write the real `~/.claude`, `~/.config/spindle` or
  `CLAUDE_CONFIG_DIR`: they pass a temp home and an env lookup function.
- Every `switch` over an enum from `internal/model` covers every value
  (`exhaustive` runs in CI).
- Errors: wrapped (`fmt.Errorf("...: %w", err)`); commands print one-line
  errors to stderr and return non-zero. No panics on user input.
- Shipped text (skills, templates, messages): present tense, imperative for
  instructions, ASD-STE100 style (one idea per sentence, at most 25 words).
  Skills and templates name no framework, product, model or harness. Core
  packages (`config`, `status`, `statusline`, `doctor`, `jobs`, `graph`,
  `engine`) name no harness: they ask an adapter through an injected
  function or a check list. Harness names appear only in
  `internal/harness/claudecode`, the install layer (`internal/install`), the
  `cmd/spindle/` wiring files, the plugin files, `install.sh` and the README.
- Do not regenerate goldens (`internal/engine/testdata/golden/`) or edit stall
  fixtures (`internal/engine/testdata/stalls/`).

## Shared symbols (roadmap §4 rule 7)

Each symbol has exactly one producing task. Consumers import it; they never
re-declare it.

| Symbol | Kind | Producer | Consumers |
|---|---|---|---|
| `state.Schema` (= 1), `state.SchemaError`, `state.RunOfJobsDir` | const, error type, func | 1 | 7, 12 |
| `config.Deadlines.IdleMinutes` (`[deadlines] idle_minutes`, default 10) | config key | 2 | 7 |
| `config.WrappedStatusline`, `config.UserStatusline()` (`[[statusline.wrapped]]`, user file only), `config.UserFile()` | type, funcs | 2 | 10, 11 |
| `config.HarnessCaps` (the single capability read point this PR adds; `nested_search` default true in `defaults.toml`) | method | 2 | 23 |
| `jobs.WaitsOn`, `jobs.treeCPUTicks` | funcs | 3 | 4 |
| `jobs.IdleState`, `Job.Idle`, `jobs.IdleAfter`, `jobs.OnIdle`, `jobs.idleSampleEvery` | type, field, hooks | 4 | 5, 7 |
| `jobs.RunBounded` | func | 9 | 10 |
| `graph.AlertIdle` (= `"idle"`), `graph.IdleReason` | const, func | 5 | 6, 7 |
| `status.FindRoot` | func | 6 | 10 |
| `status.PatchJobAlert`, `status.InstallJobAlerts` | funcs | 7 | `cmd_jobalert.go` |
| `claudecode.PluginKey`, `CLI` (= `"claude"`), `AllowRules` (spindle subcommands on its own run state and jobs; not `run`, `install`, `doctor --fix`), `LegacyPlugins`, `DefaultRefreshSeconds` (= 15), `SettingsPath`, `SettingsFiles`, `Load`, `Settings` (incl. `ShowsSpindle`, refresh get/set/unset), `LegacyKeys`, `SessionDir`, `DisableHint`, `MarketplaceAddArgs`, `InstallArgs` | consts, funcs | 8 | 10 (wiring), 11, 24 |
| `statusline.WrappedEnv` (= `"SPINDLE_STATUS_WRAPPED"`), `statusline.SessionDirFunc` | const, type | 10 | — |
| `doctor.Finding`, `doctor.Check`, `doctor.Fix`, `doctor.DoctorCommand` | types, func | 12 | 24 |
| `claudecode.DoctorChecks`, `claudecode.RefreshFix` | funcs | 24 | `cmd_doctor.go` |
| `testutil.BannedNames`, `testutil.ArgDigit` | vars | 20 | 14 |
| Template contract (report fence, required phrases, Return section) | format | this plan (section below) | 14, 15, 16, 17 |
| `templates.Names`, `templates.Get`, `spindle template` | var, func, command | 14 | 21 |
| skill lint (`TestSkills`) | test | 20 | 21, 22 |
| hook command strings in `hooks/hooks.json` | file format | 18 | 19 |
| brief search texts (`## Search`, `## Context (controller search)`) | format | 23 | 21 |

## Out of scope

Prompt-submit digest, push notifications, the `status:` fallback line,
automated legacy removal, `spindle init`, uninstall and statusline restore,
the download shim and signed releases, Codex and agy wiring, forge adapters
(roadmap §5). Deferred to the seams PR (abstraction audit): L1 (relax the
harness allow-list) and C3 (the user config path on Windows;
`config.UserFile` keeps today's XDG rule here).

## Template contract (Tasks 14–17)

Tasks 15–17 write the agent templates first; Task 14 then adds the package
and the tests that pin them, so every batch gate stays green.

- Every agent template holds exactly one fenced block with info string
  `report`: a complete example report (`+++` TOML front matter, then a body)
  that passes `report.Parse` and `report.Validate` for its role and statuses:
  implementer and fixer `done done-with-concerns blocked-context
  blocked-reasoning blocked-design needs-context`; task, final and refactor
  reviewer `pass pass-minor fail`; plan reviewer `pass fixed needs-human`;
  plan consultant `replan guidance needs-human`. A fence shown inside a
  template uses a four-backtick outer fence.
- Required phrases, verbatim: every agent template `by the PID` and `pkill`;
  implementer and fixer also `spindle run --step`, `spindle ask`,
  `Do not commit`; task and final reviewer `Do not re-run`, `[[declined]]`;
  refactor reviewer `[[declined]]`; plan reviewer `risk`, `produces`; plan
  consultant `replan`, `guidance`.
- Banned (`testutil.BannedNames`, Task 20): product, harness and model names
  and stack commands (`superpowers`, `claude`, `codex`, `gemini`,
  `antigravity`, `copilot`, `opencode`, `pytest`, `jest`, `vitest`, `npm`,
  `react`, `django`, `haiku`, `sonnet`, `opus`, `gpt-<n>`, `go test`,
  `cargo`, `AskUserQuestion`) and `$<digit>`.
- Every reviewer, plan reviewer and consultant template ends with a Return
  section: status, finding counts by severity, one line per `[[declined]]`
  entry, and the report path, under 15 lines.

## Batches

Computed by the fork's `plan-batches` from the deps declaration below
(output pasted, not hand-computed):

| Batch | Tasks |
|---|---|
| 1 | 1, 2, 3, 8, 9, 15, 16, 17, 18, 20, 25 |
| 2 | 4, 11, 12, 14, 19, 22, 23 |
| 3 | 5, 13, 21, 24 |
| 4 | 6, 7 |
| 5 | 10 |

Run at most 3 implementers at once (machine load); within a batch, start the
Opus tasks (3, 4, 5, 9, 23) first. The gate is green after every batch: the
templates are written (batch 1) before Task 14 adds the tests that pin them
(batch 2), and no test checks for skills that a later batch writes.

Same-package compile overlaps, ordered in prose (an edge would name a symbol
the task does not consume, which `plan-batches` rejects):
- batch 1: Tasks 3 and 9 both change `internal/jobs`: run 3, then 9 (or two
  worktrees);
- batch 2: Task 23 (`engine`) imports `jobs`, which Task 4 changes: run 23
  after 4 reports, or in its own worktree;
- batch 4: Tasks 6 and 7 both change `internal/status`: run 6, then 7.
Task 5 (`graph`) imports `jobs`: it starts only after Task 4 is committed
(batch order already gives this).

Deps declaration (`.superpowers/sdd/deps.txt`):

```
task: 1
files: internal/state/state.go internal/state/schema_test.go

task: 2
files: internal/config/config.go internal/config/load.go internal/config/defaults.toml internal/config/config_test.go

task: 3
files: internal/jobs/waits.go internal/jobs/waits_linux.go internal/jobs/waits_other.go internal/jobs/waits_test.go

task: 4
files: internal/jobs/idle.go internal/jobs/jobs.go internal/jobs/idle_linux_test.go
needs: 3 consumes=jobs.WaitsOn jobs.treeCPUTicks

task: 5
files: internal/graph/graph.go internal/graph/rules.go internal/graph/idle_test.go
needs: 4 consumes=jobs.IdleState Job.Idle

task: 6
files: internal/status/render.go internal/status/command.go internal/status/render_idle_test.go
needs: 5 consumes=graph.AlertIdle

task: 7
files: internal/status/status.go internal/status/jobalert.go internal/status/jobalert_test.go cmd/spindle/cmd_jobalert.go
needs: 4 consumes=jobs.OnIdle jobs.IdleAfter
needs: 5 consumes=graph.AlertIdle graph.IdleReason
needs: 2 consumes=config.Deadlines.IdleMinutes
needs: 1 consumes=state.RunOfJobsDir

task: 8
files: internal/harness/claudecode/settings.go internal/harness/claudecode/session.go internal/harness/claudecode/settings_test.go

task: 9
files: internal/jobs/bounded_unix.go internal/jobs/bounded_other.go internal/jobs/bounded_test.go

task: 10
files: internal/statusline/statusline.go internal/statusline/statusline_test.go cmd/spindle/cmd_statusline.go
needs: 9 consumes=jobs.RunBounded
needs: 8 consumes=claudecode.SessionDir
needs: 6 consumes=status.FindRoot
needs: 2 consumes=config.UserStatusline

task: 11
files: internal/install/install.go internal/install/install_test.go cmd/spindle/cmd_install.go
needs: 8 consumes=claudecode.Load claudecode.ShowsSpindle claudecode.DisableHint claudecode.DefaultRefreshSeconds
needs: 2 consumes=config.UserFile config.UserStatusline

task: 12
files: internal/doctor/doctor.go internal/doctor/doctor_test.go
needs: 1 consumes=state.SchemaError

task: 24
files: internal/harness/claudecode/doctor.go internal/harness/claudecode/doctor_test.go cmd/spindle/cmd_doctor.go
needs: 12 consumes=doctor.Finding doctor.Check doctor.Fix doctor.DoctorCommand
needs: 8 consumes=claudecode.LegacyKeys claudecode.SettingsFiles claudecode.UnsetStatusLineRefresh

task: 13
files: install.sh tests/install_test.sh README.md scripts/check.sh
needs: 11 consumes=spindle install flags --plugin-dir --yes --dry-run

task: 14
files: templates/templates.go templates/templates_test.go templates/question.md cmd/spindle/cmd_template.go
needs: 15 consumes=templates/implementer.md templates/fixer.md
needs: 16 consumes=templates/task-reviewer.md templates/final-reviewer.md templates/refactor-reviewer.md
needs: 17 consumes=templates/plan-reviewer.md templates/plan-consultant.md
needs: 20 consumes=testutil.BannedNames testutil.ArgDigit

task: 15
files: templates/implementer.md templates/fixer.md

task: 16
files: templates/task-reviewer.md templates/final-reviewer.md templates/refactor-reviewer.md

task: 17
files: templates/plan-reviewer.md templates/plan-consultant.md

task: 18
files: .claude-plugin/plugin.json .claude-plugin/marketplace.json hooks/hooks.json

task: 19
files: hooks/run-hook bin/spindle hooks/hooks_test.go
needs: 18 consumes=hooks.json command strings
needs: 20 consumes=skills/using-spindle/SKILL.md bootstrap text

task: 20
files: skills/using-spindle/SKILL.md skills/skills_test.go internal/testutil/banned.go

task: 21
files: skills/spindle/SKILL.md
needs: 20 consumes=skills.TestSkills lint contract
needs: 14 consumes=spindle template command
needs: 23 consumes=brief search section headings

task: 22
files: skills/writing-plans/SKILL.md
needs: 20 consumes=skills.TestSkills lint contract

task: 23
files: internal/engine/record.go internal/engine/brief_search_test.go
needs: 2 consumes=config.HarnessCaps

task: 25
files: docs/specs/2026-12-13-spindle-design.md
```

---

## Task 1: Run-state schema field with refuse-on-mismatch

Spec §3.2; roadmap §6.2 stage 1, §8 risks. Tier: Sonnet (tags).

```spindle-task
id = "1"
files = ["internal/state/state.go", "internal/state/schema_test.go"]
produces = ["state.Schema", "state.SchemaError", "state.RunOfJobsDir"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/state/"
risk = ["parsing-semantics", "cross-module-invariant"]
```

**Interfaces:**
- Consumes: none.
- Produces:
  - `const Schema = 1` — the run-state format this binary reads and writes.
  - `type SchemaError struct { Run string; Got, Want int }` with
    `func (e *SchemaError) Error() string` returning exactly
    `run <Run> uses state schema <Got>; this spindle reads schema <Want>: finish or abandon the run with the spindle binary that started it`.
  - `RunState.Schema int` with JSON tag `json:"schema"`, first field of the
    struct.
  - `func RunOfJobsDir(jobsDir string) (root, runID string, ok bool)` next to
    `JobsDir`: the inverse of `Open(root, runID).JobsDir()`. It returns ok
    only when `runID` passes `ValidRunID` and `Open(root, runID).JobsDir()`
    equals the cleaned `jobsDir`, so the `.spindle/runs/<id>/jobs` layout
    stays inside this package.

Decisions:
- `save` sets `rs.Schema = Schema` before encoding, always.
- `Load` decodes, then: `Schema == 0` (key absent: every state written
  before this field, all stall fixtures) is read as the literal 1 (the format
  of every state written before the field), then the mismatch check runs, so
  a later bump never relabels old state; a value that differs from `Schema`
  returns `&SchemaError{Run: rs.ID, Got: rs.Schema, Want: Schema}`
  (not wrapped further, so `errors.As` finds it). `Update` inherits this, so
  `next`, `done`, `start --new` (which loads the old run to abandon it) all
  refuse with the message. `check-ask` already fails open on any error; `check`
  prints the message and exits 1, which a stop hook treats as non-blocking.
  The statusline reads only `status.json` and is unaffected.
- Nothing else changes; goldens and stall fixtures stay byte-identical.
  Checked: no test pins `state.json` bytes (`internal/state/testdata` holds
  only ledger goldens; stall fixtures are inputs and lack the key).

- [ ] **Step 1: Write the failing test** `internal/state/schema_test.go`:

```go
package state

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveWritesSchema(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"schema": 1`) {
		t.Fatalf("state.json lacks schema 1:\n%s", b)
	}
}

func TestLoadAbsentSchemaIsCurrent(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rs, err := s.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if rs.Schema != 1 {
		t.Fatalf("Schema = %d, want 1", rs.Schema)
	}
}

func TestLoadRefusesUnknownSchema(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"schema":2,"id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = s.Load()
	var se *SchemaError
	if !errors.As(err, &se) || se.Got != 2 || se.Want != Schema {
		t.Fatalf("err = %v, want SchemaError{Got: 2}", err)
	}
	want := "run 20261214-000000-x uses state schema 2; this spindle reads schema 1: finish or abandon the run with the spindle binary that started it"
	if err.Error() != want {
		t.Fatalf("message = %q", err.Error())
	}
	if err := s.Update(func(*RunState) error { return nil }); !errors.As(err, &se) {
		t.Fatalf("Update err = %v, want SchemaError", err)
	}
}

func TestRunOfJobsDir(t *testing.T) {
	root := t.TempDir()
	s := Open(root, "20261214-000000-x")
	gotRoot, id, ok := RunOfJobsDir(s.JobsDir())
	if !ok || id != "20261214-000000-x" || gotRoot != s.Root {
		t.Fatalf("got %q %q %v", gotRoot, id, ok)
	}
	for _, d := range []string{filepath.Join(root, "jobs"), filepath.Join(root, "x", "y", "runs", "bad id", "jobs"), ""} {
		if _, _, ok := RunOfJobsDir(d); ok {
			t.Errorf("%q accepted", d)
		}
	}
}
```

- [ ] **Step 2:** `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Schema' ./internal/state/` — expect FAIL (`undefined: Schema`).
- [ ] **Step 3:** Implement the decisions in `internal/state/state.go`.
- [ ] **Step 4:** Run the task's test command — expect PASS, including the
  existing state tests.
- [ ] **Step 5:** Write your report.

## Task 2: Config: `idle_minutes`, `[[statusline.wrapped]]`, `HarnessCaps`

Spec §6 (`[[statusline.wrapped]]`, user file only), §3.9, §10.3. Tier: Sonnet.

```spindle-task
id = "2"
files = ["internal/config/config.go", "internal/config/load.go", "internal/config/defaults.toml", "internal/config/config_test.go"]
produces = ["config.Deadlines.IdleMinutes", "config.WrappedStatusline", "config.UserFile", "config.UserStatusline", "config.HarnessCaps"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/config/"
risk = ["parsing-semantics"]
```

**Interfaces:**
- Consumes: none.
- Produces:
  - `Deadlines.IdleMinutes int` (`toml:"idle_minutes"`): minutes without CPU
    time and without output after which a running job is idle. `0` disables.
  - `type WrappedStatusline struct { Settings string `toml:"settings"`; Command string `toml:"command"` }`
  - `func UserFile() (string, error)`: the exported form of today's
    `userConfigPath` (same rule); `Load` calls it.
  - `func UserStatusline() ([]WrappedStatusline, error)`: reads only the user
    file (missing file: nil, nil), decodes only `[[statusline.wrapped]]`
    (other keys are ignored here; `Load` checks them), validates each entry,
    and returns the entries in file order. Readers take the last match.
  - `type HarnessCaps struct { NestedSearch bool }` and
    `func (c *Config) HarnessCaps(harness string) HarnessCaps` — the single
    read point for harness capabilities that this PR adds. It returns
    `{NestedSearch: c.Capabilities.NestedSearch}` and ignores `harness` until
    the seams PR adds per-harness tables; then only this body changes.
    `Ladder` keeps reading `Capabilities.Advisor` (the seams PR moves it).

Decisions:
- `defaults.toml`: `[deadlines]` gains `idle_minutes = 10`; `[capabilities]`
  `nested_search` changes from `false` to `true` (the built-in harness is
  the only one this PR wires; spec §10.3 makes it true there).
  `Capabilities.NestedSearch` stays `bool`; update its comment to say
  "read through `HarnessCaps`". No harness name appears in Go code.
- `layer` gains `Statusline struct { Wrapped []WrappedStatusline `toml:"wrapped"` } `toml:"statusline"``.
  A non-user layer that defines `statusline` fails with
  `statusline: user config only` (same pattern as `processes`). `Load`
  validates the user layer's entries and keeps nothing (only
  `UserStatusline` reads them).
- Entry validation (one helper, used by `Load` and `UserStatusline`):
  `statusline.wrapped[<i>]: settings must be an absolute path` and
  `statusline.wrapped[<i>]: command is empty`. Negative `idle_minutes`:
  `deadlines.idle_minutes must be >= 0`.

- [ ] **Step 1: Write failing tests** (append to `internal/config/config_test.go`; self-contained; each points `XDG_CONFIG_HOME` at a temp dir so the real user file is never read):

```go
func writeUser(t *testing.T, body string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	user := filepath.Join(home, "spindle", "config.toml")
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(user, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return user
}

func TestIdleMinutesDefault(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, _, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Deadlines.IdleMinutes != 10 {
		t.Fatalf("IdleMinutes = %d, want 10", cfg.Deadlines.IdleMinutes)
	}
}

func TestStatuslineWrappedUserOnly(t *testing.T) {
	body := "# keep me\n[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"old\"\n\n" +
		"[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"node /h/line.js\"\n"
	user := writeUser(t, body)
	repo := t.TempDir()
	if _, _, err := Load(repo); err != nil {
		t.Fatal(err)
	}
	got, err := UserStatusline()
	want := []WrappedStatusline{{Settings: "/h/a.json", Command: "old"}, {Settings: "/h/a.json", Command: "node /h/line.js"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("UserStatusline = %+v, %v", got, err)
	}
	if p, _ := UserFile(); p != user {
		t.Fatalf("UserFile = %q, want %q", p, user)
	}
	if err := os.WriteFile(filepath.Join(repo, "spindle.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(repo); err == nil || !strings.Contains(err.Error(), "statusline: user config only") {
		t.Fatalf("repo statusline err = %v", err)
	}
}

func TestUserStatuslineIgnoresBrokenRepo(t *testing.T) {
	writeUser(t, "[[statusline.wrapped]]\nsettings = \"/h/a.json\"\ncommand = \"x\"\n")
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "spindle.toml"), []byte("not = [valid"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := UserStatusline(); err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestStatuslineWrappedValidation(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"[[statusline.wrapped]]\nsettings = \"rel.json\"\ncommand = \"x\"\n", "statusline.wrapped[0]: settings must be an absolute path"},
		{"[[statusline.wrapped]]\nsettings = \"/a.json\"\ncommand = \"\"\n", "statusline.wrapped[0]: command is empty"},
		{"[deadlines]\nidle_minutes = -1\n", "deadlines.idle_minutes must be >= 0"},
	} {
		writeUser(t, tc.body)
		if _, _, err := Load(t.TempDir()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("body %q: err = %v, want %q", tc.body, err, tc.want)
		}
	}
}

func TestHarnessCapsNestedSearch(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := t.TempDir()
	cfg, _, err := Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HarnessCaps(cfg.Harness).NestedSearch {
		t.Fatal("default NestedSearch is false")
	}
	if err := os.WriteFile(filepath.Join(repo, "spindle.toml"), []byte("[capabilities]\nnested_search = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg, _, err = Load(repo); err != nil || cfg.HarnessCaps(cfg.Harness).NestedSearch {
		t.Fatalf("explicit false ignored: %v", err)
	}
}
```

- [ ] **Step 2:** Run `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Idle|Statusline|HarnessCaps' ./internal/config/` — expect FAIL.
- [ ] **Step 3:** Implement. Keep `ModelsCommand` output unchanged.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 3: What a stalled job waits on (`jobs.WaitsOn`)

Roadmap row 1b (idle-job alert). Motivation: a gate waited 41 minutes on a
lock its own job held. Tier: **Opus** (path `internal/jobs`, user decision 4).

```spindle-task
id = "3"
files = ["internal/jobs/waits.go", "internal/jobs/waits_linux.go", "internal/jobs/waits_other.go", "internal/jobs/waits_test.go"]
produces = ["jobs.WaitsOn", "jobs.treeCPUTicks"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Waits|Locks|CPUTicks|Fdinfo' ./internal/jobs/"
risk = ["parsing-semantics", "platform-specific", "process-control"]
```

**Interfaces:**
- Consumes (existing helpers, reuse them; only `/proc/locks` and `fdinfo`
  parsing are new): `readStat(pid) ([]string, error)` (`proc_unix.go`;
  fields after the comm, so utime..cstime are indices 11–14),
  `procParent(pid)` and `procName(pid)` (`tag_linux.go`), `listProcs()`
  (`tag_linux.go`, the user's processes only), `pidAlive(pid)`.
- Produces:
  - `func WaitsOn(pids []int) string` — one line naming what the processes
    wait on; `""` when nothing is readable (and always `""` off Linux).
  - `func treeCPUTicks(pids []int) (ticks uint64, ok bool)` — sum of
    utime+stime+cutime+cstime over `pids`, read through `readStat`
    (indices 11–14); vanished pids add 0; `ok` is false off Linux.
  - Pure helpers in `waits.go` (all OS, unit-tested):
    `type lockEntry struct { Blocked bool; Type string; PID int; Dev string; Ino uint64 }`,
    `func parseLocks(text string) []lockEntry`,
    `func fdinfoIno(text string) (uint64, bool)`,
    `func describeWaits(locks []lockEntry, in map[int]bool, leaves []int, p procView) string`
    with `type procView struct { Comm func(pid int) string; Wchan func(pid int) string; LockPath func(pid int, ino uint64) string; Alive func(pid int) bool; FDHolders func(ino uint64) []int }`.

Facts probed on the dev host (2026-12-13, kernel 6.8, unprivileged): an
outer `flock F bash -c 'flock F sleep 1'` gives these `/proc/locks` lines
(note the double space after `FLOCK`):

```
1: FLOCK  ADVISORY  WRITE 1222384 08:01:172004 0 EOF
1: -> FLOCK  ADVISORY  WRITE 1222386 08:01:172004 0 EOF
```

`/proc/<pid>/wchan` is readable: holder `do_wait`, waiter
`locks_lock_inode_wait`. `/proc/<pid>/stack` is **not** readable
(`Permission denied`). `/proc/<pid>/fdinfo/<fd>` carries `ino:\t172004`, and
an fd that holds a lock also carries a `lock:` line; the waiter has the lock
file open twice (fd 3 inherited from the holder, fd 4 its own).

Decisions:
- `parseLocks`: per line, `strings.Fields`; drop the leading `N:`; an `->`
  field marks `Blocked`; then `TYPE ADVISORY|MANDATORY READ|WRITE PID MAJ:MIN:INO START END`.
  `Dev` is `MAJ:MIN` as printed; `Ino` decimal. Malformed lines are skipped.
  A `PID` of `-1` (open file description locks) is kept with `PID: -1`.
- `describeWaits`, in order:
  1. For each blocked entry whose PID is in `in`, sorted by PID: the holder is
     the first non-blocked entry with the same `Dev` and `Ino`. Text:
     `pid <W> (<comm>) waits for <type> lock on <path> held by pid <H> (<comm>), inside this job`
     (`outside this job` when H is not in `in`; `held by an unknown process`
     when no holder entry). `<type>` is the lowercased `Type`. `<path>` is
     `LockPath(W, ino)`, or `inode <Dev>:<Ino>` when empty.
     When the holder pid is gone (`Alive(H)` false; the lock lives on in an
     inherited fd, as in the leaked-`sleep` incident, roadmap §2.4), the
     holder part becomes `held by pid <H> (gone), lock still open in pid <P1> (<comm>), pid <P2> (<comm>)`,
     listing `FDHolders(ino)` (pids of the set whose fdinfo for that inode
     carries a `lock:` line), each tagged `inside this job` or
     `outside this job` as above; with no fd holder: `held by pid <H> (gone)`.
  2. Else, for up to 3 `leaves` (sorted): `pid <P> (<comm>) waits in <wchan>`;
     a wchan of `""` or `0` gives `pid <P> (<comm>) is running`.
  3. Parts join with `; `.
- `WaitsOn` (Linux): reads `/proc/locks` once; `in` = the pids; leaves = pids
  with no child among the pids (parents through `procParent`); `Comm` is
  `procName`; `Wchan` reads `/proc/<pid>/wchan`;
  `LockPath` scans `/proc/<pid>/fdinfo/*` for `ino:` equal to `ino` and
  returns `os.Readlink` of the matching `/proc/<pid>/fd/<n>`; `Alive` is
  `pidAlive`; `FDHolders` iterates `listProcs()` and keeps the pids with an
  fdinfo whose `ino:` matches and that carries a `lock:` line. Any read error
  yields the empty value for that field; `WaitsOn` never fails.
- It reads only; it signals nothing (roadmap §4 rule 4).

- [ ] **Step 1: Write failing tests** `internal/jobs/waits_test.go`:

```go
package jobs

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const probeLocks = "1: FLOCK  ADVISORY  WRITE 1222384 08:01:172004 0 EOF\n" +
	"1: -> FLOCK  ADVISORY  WRITE 1222386 08:01:172004 0 EOF\n" +
	"2: POSIX  ADVISORY  READ 99 00:1f:55 0 EOF\n" +
	"garbage line\n"

func TestParseLocks(t *testing.T) {
	got := parseLocks(probeLocks)
	want := []lockEntry{
		{Blocked: false, Type: "FLOCK", PID: 1222384, Dev: "08:01", Ino: 172004},
		{Blocked: true, Type: "FLOCK", PID: 1222386, Dev: "08:01", Ino: 172004},
		{Blocked: false, Type: "POSIX", PID: 99, Dev: "00:1f", Ino: 55},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestFdinfoIno(t *testing.T) {
	ino, ok := fdinfoIno("pos:\t0\nflags:\t0100000\nmnt_id:\t30\nino:\t172004\nlock:\t1: FLOCK ...\n")
	if !ok || ino != 172004 {
		t.Fatalf("ino = %d, %v", ino, ok)
	}
}

func fakeView() procView {
	comm := map[int]string{1222384: "flock", 1222386: "flock", 7: "sleep"}
	wchan := map[int]string{7: "hrtimer_nanosleep", 8: "0"}
	return procView{
		Comm:     func(p int) string { return comm[p] },
		Wchan:    func(p int) string { return wchan[p] },
		LockPath:  func(int, uint64) string { return "/tmp/go-heavy.lock" },
		Alive:     func(p int) bool { return p != 1222384 || !holderGone },
		FDHolders: func(uint64) []int { return []int{4242} },
	}
}

var holderGone bool

func TestDescribeWaitsGoneHolder(t *testing.T) {
	holderGone = true
	t.Cleanup(func() { holderGone = false })
	in := map[int]bool{1222386: true}
	got := describeWaits(parseLocks(probeLocks), in, []int{1222386}, fakeView())
	want := "pid 1222386 (flock) waits for flock lock on /tmp/go-heavy.lock held by pid 1222384 (gone), lock still open in pid 4242 (), outside this job"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestDescribeWaitsSelfHeldLock(t *testing.T) {
	in := map[int]bool{1222384: true, 1222386: true}
	got := describeWaits(parseLocks(probeLocks), in, []int{1222386}, fakeView())
	want := "pid 1222386 (flock) waits for flock lock on /tmp/go-heavy.lock held by pid 1222384 (flock), inside this job"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestDescribeWaitsOutsideHolder(t *testing.T) {
	got := describeWaits(parseLocks(probeLocks), map[int]bool{1222386: true}, []int{1222386}, fakeView())
	if !strings.HasSuffix(got, "held by pid 1222384 (flock), outside this job") {
		t.Fatalf("got %q", got)
	}
}

func TestDescribeWaitsWchanLeaves(t *testing.T) {
	got := describeWaits(nil, map[int]bool{7: true, 8: true}, []int{8, 7}, fakeView())
	want := "pid 7 (sleep) waits in hrtimer_nanosleep; pid 8 () is running"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestWaitsOnRealFlock: this test process holds a flock on a temp file and a
// child flock(1) blocks on it, so the holder is inside the pid set.
func TestWaitsOnRealFlock(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	bin, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("flock(1) not installed")
	}
	path := filepath.Join(t.TempDir(), "held.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(bin, path, "true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	if pid <= 1 {
		t.Fatalf("bad child pid %d", pid)
	}
	adopt(t, pid) // recorded with its start token; TestMain's survivor check sees it
	t.Cleanup(func() { child.Process.Kill(); child.Wait() })
	self := os.Getpid()
	var got string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got = WaitsOn([]int{self, pid}); strings.Contains(got, "held by") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	want := "pid " + strconv.Itoa(pid) + " (flock) waits for flock lock on " + path +
		" held by pid " + strconv.Itoa(self)
	if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "inside this job") {
		t.Fatalf("got  %q\nwant prefix %q", got, want)
	}
}

func TestTreeCPUTicksSelf(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	if _, ok := treeCPUTicks([]int{os.Getpid(), 1 << 30}); !ok {
		t.Fatal("treeCPUTicks not ok on linux")
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL (undefined names).
- [ ] **Step 3:** Implement `waits.go` (pure, no build tag), `waits_linux.go`
  (`//go:build linux`), `waits_other.go` (`//go:build !linux`: `WaitsOn`
  returns `""`, `treeCPUTicks` returns `0, false`).
- [ ] **Step 4:** Run the task's test command — expect PASS. Then check no
  `flock` child survived (`ps -o pid,args --ppid $$`), per the process-test
  rules.
- [ ] **Step 5:** Write your report.

## Task 4: Idle watcher in the job supervisor

Roadmap row 1b. Tier: **Opus** (path `internal/jobs`).

```spindle-task
id = "4"
files = ["internal/jobs/idle.go", "internal/jobs/jobs.go", "internal/jobs/idle_linux_test.go"]
produces = ["jobs.IdleState", "jobs.Job.Idle", "jobs.IdleAfter", "jobs.OnIdle", "jobs.idleSampleEvery"]
consumes = ["jobs.WaitsOn", "jobs.treeCPUTicks"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Idle' ./internal/jobs/"
risk = ["concurrency", "process-control", "platform-specific"]
```

**Interfaces:**
- Consumes (Task 3): `WaitsOn(pids []int) string`,
  `treeCPUTicks(pids []int) (uint64, bool)`.
- Produces:
  - `type IdleState struct { Since time.Time `json:"since"`; WaitsOn string `json:"waits_on"` }`
  - `Job.Idle *IdleState `json:"idle,omitempty"`` (job record field; the
    record is the source of truth for the alert).
  - `var IdleAfter func(j *Job) time.Duration` — nil or a non-positive result
    means no watch. Installed by Task 7.
  - `var OnIdle func(j *Job)` — called with a copy of the record after `Idle`
    is set (non-nil) or cleared (nil). Installed by Task 7.
  - `var idleSampleEvery = 30 * time.Second` (tests lower it).

Decisions:
- `supervise` starts `stopIdle := startIdleWatch(jobsDir, id, os.Getpid(), job.Log)`
  right after `startSupervisorSampler` (so queued jobs are never watched) and
  calls `stopIdle()` right after `cmd.Wait()` returns, before `endJob`.
- `startIdleWatch` (in `idle.go`): if `IdleAfter == nil` or
  `IdleAfter(&job) <= 0`, it returns a no-op. Else a goroutine samples every
  `idleSampleEvery`: `pids` = the pids of `listBelow(self)` (the supervisor's
  subreaper tree); the activity key is `(treeCPUTicks(pids), log file size,
  sorted pid list)`. If `treeCPUTicks` is not ok, the watch stops (no alert
  off Linux). A changed key resets the quiet start. When quiet for at least
  `IdleAfter`, and `Idle` is not set: write `Idle = &IdleState{Since: quietStart, WaitsOn: WaitsOn(pids)}`
  with `update`. When the key changes while `Idle` is set: clear `Idle` with
  `update`. One record write per transition. OnIdle, though, runs on
  **every** sample while `Idle` is set (and once at the clear), so a pass
  that wrote a stale `status.json` is repaired within one sample (Task 7
  skips equal writes).
- `stop()` ends and joins the goroutine. If the record still has `Idle`, it
  clears it and calls OnIdle once, so an ended job never leaves an alert.
- OnIdle runs through the same recover-and-bound wrapper as OnExit:
  generalize `callOnExit` into `callHook(fn func(*Job), job Job)` and use it
  for both (OnExit behaviour and tests unchanged). `IdleAfter` is called
  once at start through a recover wrapper too: a panic gives 0 (no watch).
- The watcher never signals or stops anything.

- [ ] **Step 1: Write the failing test** `internal/jobs/idle_linux_test.go`:

```go
package jobs

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIdleSetThenClearedOnExit(t *testing.T) {
	oldEvery, oldAfter, oldHook := idleSampleEvery, IdleAfter, OnIdle
	t.Cleanup(func() { idleSampleEvery, IdleAfter, OnIdle = oldEvery, oldAfter, oldHook })
	idleSampleEvery = 20 * time.Millisecond
	IdleAfter = func(*Job) time.Duration { return 150 * time.Millisecond }
	var mu sync.Mutex
	var calls []*IdleState
	OnIdle = func(j *Job) { mu.Lock(); calls = append(calls, j.Idle); mu.Unlock() }

	dir := newJobsDir(t)
	id, done := superviseInProcess(t, dir, []string{"sh", "-c", "sleep 2; echo wake"}, time.Minute)
	waitFor(t, "idle recorded", func() bool { j, err := Get(dir, id); return err == nil && j.Idle != nil })
	j, _ := Get(dir, id)
	if !strings.Contains(j.Idle.WaitsOn, "(sleep)") {
		t.Errorf("WaitsOn = %q, want the sleeping leaf", j.Idle.WaitsOn)
	}
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	if j, _ = Get(dir, id); j.Idle != nil {
		t.Fatalf("Idle kept after the job ended: %+v", j.Idle)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) < 2 || calls[0] == nil || calls[len(calls)-1] != nil {
		t.Fatalf("OnIdle calls = %v, want set first and cleared last", calls)
	}
}

func TestNoWatchWithoutIdleAfter(t *testing.T) {
	oldEvery, oldAfter, oldHook := idleSampleEvery, IdleAfter, OnIdle
	t.Cleanup(func() { idleSampleEvery, IdleAfter, OnIdle = oldEvery, oldAfter, oldHook })
	idleSampleEvery = 10 * time.Millisecond
	IdleAfter = nil
	called := false
	OnIdle = func(*Job) { called = true }
	dir := newJobsDir(t)
	_, done := superviseInProcess(t, dir, []string{"sleep", "0.3"}, time.Minute)
	<-done
	if called {
		t.Fatal("OnIdle called with no IdleAfter")
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement. Read `jobs.go` `supervise`, `update` and
  `callOnExit` first.
- [ ] **Step 4:** Run the task's test command, then the whole package once
  (`GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/jobs/`, in the
  background) — expect PASS. Check for surviving `sleep` processes.
- [ ] **Step 5:** Write your report.

## Task 5: `idle` alert kind in the graph

Spec §3.9 (`alert` is the most urgent nested state). Tier: **Opus** (path
`internal/graph`).

```spindle-task
id = "5"
files = ["internal/graph/graph.go", "internal/graph/rules.go", "internal/graph/idle_test.go"]
produces = ["graph.AlertIdle", "graph.IdleReason"]
consumes = ["jobs.IdleState", "jobs.Job.Idle"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/graph/"
risk = ["cross-module-invariant"]
```

**Interfaces:**
- Consumes (Task 4): `Job.Idle *jobs.IdleState`.
- Produces: `const AlertIdle = "idle"` in the alert-kind block, and
  `func IdleReason(j jobs.Job) string` (Task 7 builds its alert with it, so
  the text has one owner).

Decisions:
- `walker.alert` adds one candidate per job with `w.in.JobAlive[j.ID]` and
  `j.Idle != nil`: `Alert{Kind: AlertIdle, Step: j.Step, Reason: IdleReason(j)}`
  (`Step` is `job-<id>` when `j.Step` is empty).
  `IdleReason`: `job <id> idle since <Since UTC as 15:04>: <WaitsOn>`, or
  `...: no CPU or output` when `WaitsOn` is empty.
- Rank: `needs-you 0, idle 1, late 2, queued 3`.
- `emit`'s running-job wait line gains ` (idle: <WaitsOn or "no CPU or output">)`
  when the alive job has `Idle`; unchanged otherwise, so goldens and stall
  tests stay byte-identical.

- [ ] **Step 1: Write the failing test** `internal/graph/idle_test.go`
  (`checkingInput` and `jobAt` are existing helpers in this package's tests):

```go
package graph

import (
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/model"
)

// idleLateAgent is a late agent step (the closure in control_test.go is
// local to one test, so this file has its own).
func idleLateAgent(in *Input) {
	r := running("task-2/implement", model.StepKindAgent)
	r.Deadline = at(100)
	put(in, r)
}

func idleJob(in *Input, waits string) {
	j := jobAt("j1", "task-1/code-check")
	j.Idle = &jobs.IdleState{Since: at(90), WaitsOn: waits}
	in.Jobs = []jobs.Job{j}
	in.JobAlive["j1"], in.JobState["j1"] = true, jobs.StateRunning
}

func TestIdleAlert(t *testing.T) {
	in := checkingInput()
	idleJob(&in, "pid 7 (flock) waits for flock lock on /tmp/x.lock held by pid 6 (flock), inside this job")
	got := Decide(in).Alert
	want := Alert{Kind: AlertIdle, Step: "task-1/code-check",
		Reason: "job j1 idle since " + at(90).UTC().Format("15:04") + ": pid 7 (flock) waits for flock lock on /tmp/x.lock held by pid 6 (flock), inside this job"}
	if got == nil || *got != want {
		t.Fatalf("alert = %+v, want %+v", got, want)
	}
	if want.Reason != IdleReason(in.Jobs[0]) {
		t.Fatalf("IdleReason = %q", IdleReason(in.Jobs[0]))
	}
}

func TestIdleRanksBelowNeedsYouAboveLate(t *testing.T) {
	in := checkingInput()
	idleJob(&in, "")
	idleLateAgent(&in)
	if got := Decide(in).Alert; got == nil || got.Kind != AlertIdle || !strings.HasSuffix(got.Reason, "no CPU or output") {
		t.Fatalf("alert = %+v, want idle over late", got)
	}
	put(&in, humanRunning("human/q1"))
	if got := Decide(in).Alert; got == nil || got.Kind != AlertNeedsYou {
		t.Fatalf("alert = %+v, want needs-you", got)
	}
}

// With checkingInput the code-check job is the only open work, so Ready is
// empty and Waiting holds its line (as the queued cases in control_test.go).
func TestIdleWaitLine(t *testing.T) {
	in := checkingInput()
	idleJob(&in, "pid 7 (sleep) waits in hrtimer_nanosleep")
	d := Decide(in)
	want := []string{"task-1/code-check: job j1 running (idle: pid 7 (sleep) waits in hrtimer_nanosleep)"}
	if len(d.Ready) != 0 || !slices.Equal(d.Waiting, want) {
		t.Fatalf("ready = %v, waiting = %q", ids(d.Ready), d.Waiting)
	}
	idleJob(&in, "")
	if d = Decide(in); !slices.Equal(d.Waiting, []string{"task-1/code-check: job j1 running (idle: no CPU or output)"}) {
		t.Fatalf("waiting = %q", d.Waiting)
	}
}
```

  (Add `"slices"` to the imports.)
- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the task's test command, and
  `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Stall|Golden' ./internal/engine/` (in the
  background) to prove the goldens and stall tests still pass — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 6: Render the idle alert; export `FindRoot`

Spec §3.9 statusline layout. Tier: Haiku.

```spindle-task
id = "6"
files = ["internal/status/render.go", "internal/status/command.go", "internal/status/render_idle_test.go"]
produces = ["status.FindRoot"]
consumes = ["graph.AlertIdle"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/status/"
risk = []
```

**Interfaces:**
- Consumes (Task 5): `graph.AlertIdle`.
- Produces: `func FindRoot(dir string) (string, bool)` — today's unexported
  `findRoot`, renamed and exported; `statusMain` calls it.

Decisions:
- `alertLine` case `graph.AlertIdle`: glyph `g.late` (`⌛`, ASCII `~`), long
  label `idle`, short label `idle`, colour yellow. So wide/medium:
  `⌛ idle: <reason>`; narrow: `⌛ idle`.

- [ ] **Step 1: Write the failing test** `internal/status/render_idle_test.go`:

```go
package status

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
)

func TestRenderIdleAlert(t *testing.T) {
	s := &Snapshot{Schema: Schema, Run: "r", Active: true, Phase: "gates",
		Alert: &Alert{Kind: graph.AlertIdle, Step: "gate/check", Reason: "job j1 idle since 10:00: no CPU or output"},
		Running: []string{}, Next: []string{}}
	for _, tc := range []struct {
		env  LineEnv
		want string
	}{
		{LineEnv{Width: 120}, "⌛ idle: job j1 idle since 10:00: no CPU or output"},
		{LineEnv{Width: 40}, "⌛ idle"},
		{LineEnv{Width: 40, ASCII: true}, "~ idle"},
		{LineEnv{Width: 40, Color: true}, "\x1b[33m⌛ idle\x1b[0m"},
	} {
		if got := RenderLine(s, tc.env); got != tc.want {
			t.Errorf("env %+v: got %q, want %q", tc.env, got, tc.want)
		}
	}
}

func TestFindRoot(t *testing.T) {
	root := t.TempDir()
	if err := Write(root, Snapshot{Schema: Schema, Run: "r"}); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := FindRoot(sub); !ok || got != root {
		t.Fatalf("FindRoot = %q, %v", got, ok)
	}
	if _, ok := FindRoot(t.TempDir()); ok {
		t.Fatal("FindRoot found a root in an empty dir")
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 7: Idle alert reaches `status.json` without a pass

Spec §3.9 (amended by Task 25, Open reading 1). Tier: Sonnet.

```spindle-task
id = "7"
files = ["internal/status/status.go", "internal/status/jobalert.go", "internal/status/jobalert_test.go", "cmd/spindle/cmd_jobalert.go"]
produces = ["status.PatchJobAlert", "status.InstallJobAlerts"]
consumes = ["jobs.OnIdle", "jobs.IdleAfter", "graph.AlertIdle", "graph.IdleReason", "config.Deadlines.IdleMinutes", "state.RunOfJobsDir"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/status/"
risk = ["concurrency", "cross-module-invariant"]
```

**Interfaces:**
- Consumes: `jobs.OnIdle`, `jobs.IdleAfter`, `jobs.Job` (Task 4);
  `graph.AlertIdle`, `func IdleReason(j jobs.Job) string` (Task 5);
  `config.Load`, `Deadlines.IdleMinutes` (Task 2);
  `func RunOfJobsDir(jobsDir string) (root, runID string, ok bool)` (Task 1);
  `flock.Lock(path string, timeout time.Duration) (func(), error)`.
- Produces:
  - `func PatchJobAlert(root, run, step string, a *Alert) error`
  - `func InstallJobAlerts()` — sets `jobs.IdleAfter` and `jobs.OnIdle`.
  - `cmd/spindle/cmd_jobalert.go`: `func init() { status.InstallJobAlerts() }`.

Decisions:
- Lock file: `workspace.StatusFile(root) + ".lock"` (derived, no `.spindle`
  literal). `Write` takes it with `flock.Lock(path, 2*time.Second)`; on
  timeout `Write` returns the error (the pass prints it and goes on, as
  today). `PatchJobAlert` takes it with a 500 ms timeout and returns the
  error on timeout. Neither ever blocks without a bound.
- `PatchJobAlert`: `Read`; return nil when the file is missing, `Run != run`,
  or not `Active`. With `a != nil`: when the current alert equals `*a`, write
  nothing; when it is `needs-you`, write nothing; else set `Alert = a`. With
  `a == nil`: clear the alert only when it is `idle` and its `Step == step`;
  else write nothing. A write sets `Updated` to now and is atomic.
- Why re-patching works: Task 4 calls OnIdle on every sample while a job is
  idle, so a pass that wrote a stale snapshot (read before the job went
  idle) is repaired within one sample, and two idle jobs restore each other
  after one is cleared. The skip-on-equal keeps that cheap.
- `InstallJobAlerts`:
  - `IdleAfter(j)`: repo root `gitx.Open(j.Dir)`, then `config.Load(root)`;
    any error gives 0 (no watch; the default lives only in `defaults.toml`);
    else `IdleMinutes` minutes.
  - `OnIdle(j)`: `root, runID, ok := state.RunOfJobsDir(filepath.Dir(j.Log))`;
    not ok → return (jobs outside a run raise nothing). Step is `j.Step`, or
    `job-<id>` when empty. `a` is nil when `j.Idle == nil`, else
    `&Alert{Kind: graph.AlertIdle, Step: step, Reason: graph.IdleReason(*j)}`.
    An error appends `spindle: idle alert: <err>` to `j.Log` (open with
    `O_APPEND`; a missing log is skipped).
- The job record stays the source of truth: the next engine pass re-derives
  the same alert from `Job.Idle` through the same `graph.IdleReason`.

- [ ] **Step 1: Write the failing test** `internal/status/jobalert_test.go`:

```go
package status

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
)

func activeSnap(alert *Alert) Snapshot {
	return Snapshot{Schema: Schema, Run: "20261214-000000-x", Active: true, Phase: "gates",
		Alert: alert, Running: []string{}, Next: []string{}}
}

func TestPatchSetsIdleWithoutPass(t *testing.T) {
	root := t.TempDir()
	if err := Write(root, activeSnap(nil)); err != nil {
		t.Fatal(err)
	}
	a := &Alert{Kind: graph.AlertIdle, Step: "gate/check", Reason: "job j1 idle since 10:00: no CPU or output"}
	if err := PatchJobAlert(root, "20261214-000000-x", "gate/check", a); err != nil {
		t.Fatal(err)
	}
	s, err := Read(root)
	if err != nil || s.Alert == nil || *s.Alert != *a {
		t.Fatalf("alert = %+v, err %v", s.Alert, err)
	}
	before, _ := os.Stat(StatusPathForTest(root))
	time.Sleep(10 * time.Millisecond)
	if err := PatchJobAlert(root, "20261214-000000-x", "gate/check", a); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(StatusPathForTest(root)); !after.ModTime().Equal(before.ModTime()) {
		t.Error("an equal alert was written again")
	}
	if err := PatchJobAlert(root, "20261214-000000-x", "gate/check", nil); err != nil {
		t.Fatal(err)
	}
	if s, _ = Read(root); s.Alert != nil {
		t.Fatalf("alert not cleared: %+v", s.Alert)
	}
}

func TestPatchKeepsNeedsYouAndOtherRuns(t *testing.T) {
	root := t.TempDir()
	needs := &Alert{Kind: graph.AlertNeedsYou, Step: "human/q", Reason: "which way?"}
	if err := Write(root, activeSnap(needs)); err != nil {
		t.Fatal(err)
	}
	idle := &Alert{Kind: graph.AlertIdle, Step: "gate/check", Reason: "r"}
	if err := PatchJobAlert(root, "20261214-000000-x", "gate/check", idle); err != nil {
		t.Fatal(err)
	}
	if s, _ := Read(root); *s.Alert != *needs {
		t.Fatalf("needs-you replaced: %+v", s.Alert)
	}
	if err := PatchJobAlert(root, "20261214-000000-x", "other/step", nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := Read(root); *s.Alert != *needs {
		t.Fatalf("clear touched a non-idle alert: %+v", s.Alert)
	}
	if err := PatchJobAlert(root, "20990101-000000-y", "gate/check", idle); err != nil {
		t.Fatal(err)
	}
	if s, _ := Read(root); *s.Alert != *needs {
		t.Fatal("patch for another run changed the file")
	}
}

func TestPatchMissingFileIsNoop(t *testing.T) {
	if err := PatchJobAlert(t.TempDir(), "20261214-000000-x", "s", &Alert{Kind: graph.AlertIdle}); err != nil {
		t.Fatal(err)
	}
}

func TestOnIdleWritesGraphReason(t *testing.T) {
	root := t.TempDir()
	store, err := state.NewRun(root, &state.RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(root, activeSnap(nil)); err != nil {
		t.Fatal(err)
	}
	j := jobs.Job{ID: "j1", Step: "gate/check", Dir: root,
		Log:  filepath.Join(store.JobsDir(), "j1.log"),
		Idle: &jobs.IdleState{Since: time.Date(2026, 12, 14, 10, 7, 0, 0, time.UTC), WaitsOn: "pid 7 (sleep) waits in hrtimer_nanosleep"}}
	old := jobs.OnIdle
	t.Cleanup(func() { jobs.OnIdle = old })
	InstallJobAlerts()
	jobs.OnIdle(&j)
	s, _ := Read(root)
	if s.Alert == nil || s.Alert.Kind != graph.AlertIdle || s.Alert.Reason != graph.IdleReason(j) || s.Alert.Step != "gate/check" {
		t.Fatalf("alert = %+v", s.Alert)
	}
	j.Idle = nil
	jobs.OnIdle(&j)
	if s, _ = Read(root); s.Alert != nil {
		t.Fatalf("not cleared: %+v", s.Alert)
	}
}
```

  `StatusPathForTest` is a one-line helper the test file defines:
  `func StatusPathForTest(root string) string { return workspace.StatusFile(root) }`
  (import `internal/workspace`).
- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 8: Claude Code settings adapter

Spec §9 (settings paths, `CLAUDE_CONFIG_DIR`), §10.2. Tier: Sonnet.

```spindle-task
id = "8"
files = ["internal/harness/claudecode/settings.go", "internal/harness/claudecode/session.go", "internal/harness/claudecode/settings_test.go"]
produces = ["claudecode.PluginKey", "claudecode.CLI", "claudecode.AllowRules", "claudecode.LegacyPlugins", "claudecode.DefaultRefreshSeconds", "claudecode.DisableHint", "claudecode.MarketplaceAddArgs", "claudecode.InstallArgs", "claudecode.SettingsPath", "claudecode.SettingsFiles", "claudecode.Load", "claudecode.Settings", "claudecode.LegacyKeys", "claudecode.SessionDir"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/harness/claudecode/"
risk = ["parsing-semantics"]
```

**Interfaces:**
- Consumes: `state.WriteFileAtomic(dir, name string, data []byte) error`.
- Produces (package `claudecode`):

```go
const PluginKey = "spindle@spindle"
// AllowRules: as built, a []string var of rules for spindle's own run-state commands
// (see internal/harness/claudecode/settings.go); the broad rule below was
// replaced in the final fix wave because it also allowed `spindle run -- <cmd>`.
const AllowRule = "Bash(spindle *)"
var LegacyPlugins = []string{"superpowers", "superpowers-custom"}

// SettingsPath is $CLAUDE_CONFIG_DIR/settings.json, else <home>/.claude/settings.json.
func SettingsPath(getenv func(string) string, home string) string
// SettingsFiles is SettingsPath, then <repoRoot>/.claude/settings.json and
// <repoRoot>/.claude/settings.local.json; repoRoot "" gives only the first.
func SettingsFiles(getenv func(string) string, home, repoRoot string) []string

type Settings struct { Path string /* unexported ordered object */ }
func Load(path string) (*Settings, error) // a missing file is an empty object
func (s *Settings) Save() error            // atomic; mode 0644
func (s *Settings) HasAllow(rule string) bool
func (s *Settings) AddAllow(rule string)   // permissions.allow, appended once
func (s *Settings) StatusLine() (typ, command string, ok bool)
func (s *Settings) SetStatusLineCommand(command string) // {"type":"command","command":...}, keeps other statusLine keys
// DefaultRefreshSeconds is the statusLine.refreshInterval install sets when
// the user has none. Change the default here only.
const DefaultRefreshSeconds = 15
func (s *Settings) StatusLineRefresh() (seconds int, ok bool)
// SetStatusLineRefresh sets statusLine.refreshInterval only when it is
// absent; it reports whether it changed anything.
func (s *Settings) SetStatusLineRefresh(seconds int) bool
// UnsetStatusLineRefresh removes statusLine.refreshInterval only when it
// equals seconds; it reports whether it changed anything.
func (s *Settings) UnsetStatusLineRefresh(seconds int) bool
// ShowsSpindle: the statusLine command, with single quotes removed, starts
// with exe and contains " statusline". Install and doctor both use it.
func (s *Settings) ShowsSpindle(exe string) bool
// The harness CLI strings, owned here only.
func DisableHint(key string) string          // "claude plugin disable " + key
func MarketplaceAddArgs(src string) []string // {"plugin", "marketplace", "add", src}
func InstallArgs() []string                  // {"plugin", "install", PluginKey}
func (s *Settings) EnabledPlugins() map[string]bool
// LegacyKeys lists the enabled keys whose part before '@' is in LegacyPlugins, sorted.
func LegacyKeys(enabled map[string]bool) []string
// SessionDir reads the statusline stdin JSON: workspace.current_dir, else cwd;
// only an absolute path to an existing directory counts.
func SessionDir(stdin []byte) (string, bool)
```

Decisions:
- Key order survives a load/save: the top-level object and the
  `permissions`, `statusLine` and `enabledPlugins` objects are decoded as
  ordered member lists (`json.Decoder.Token` over keys, `json.RawMessage`
  values); untouched members are written back byte-for-byte; new members go
  last. Output is indented with two spaces and ends with a newline.
- A file that is not a JSON object is an error naming the path; `Save` never
  runs after a failed `Load`.

- [ ] **Step 1: Write failing tests** `internal/harness/claudecode/settings_test.go`:

```go
package claudecode

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSettingsPath(t *testing.T) {
	if got := SettingsPath(env(nil), "/h"); got != "/h/.claude/settings.json" {
		t.Fatal(got)
	}
	if got := SettingsPath(env(map[string]string{"CLAUDE_CONFIG_DIR": "/alt"}), "/h"); got != "/alt/settings.json" {
		t.Fatal(got)
	}
	got := SettingsFiles(env(nil), "/h", "/repo")
	want := []string{"/h/.claude/settings.json", "/repo/.claude/settings.json", "/repo/.claude/settings.local.json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestEditKeepsOrderAndUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	src := `{"zeta": 1, "permissions": {"deny": ["x"], "allow": ["Read"]}, "statusLine": {"type": "command", "command": "node a.js", "padding": 0}, "alpha": {"b": 2}}`
	os.WriteFile(path, []byte(src), 0o644)
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s.AddAllow(AllowRule)
	s.AddAllow(AllowRule)
	s.SetStatusLineCommand("/bin/spindle statusline")
	if !s.SetStatusLineRefresh(DefaultRefreshSeconds) || s.SetStatusLineRefresh(30) {
		t.Error("refresh not set once")
	}
	if !s.ShowsSpindle("/bin/spindle") || s.ShowsSpindle("/other/spindle") {
		t.Error("ShowsSpindle wrong")
	}
	if s.UnsetStatusLineRefresh(30) {
		t.Error("removed a refresh that differs")
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	out := string(b)
	for _, want := range []string{`"Bash(spindle *)"`, `"command": "/bin/spindle statusline"`, `"padding": 0`, `"deny"`, `"refreshInterval": 15`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if strings.Count(out, "Bash(spindle *)") != 1 {
		t.Error("allow rule added twice")
	}
	if strings.Index(out, `"zeta"`) > strings.Index(out, `"alpha"`) {
		t.Error("top-level order changed")
	}
	s2, _ := Load(path)
	if typ, cmd, ok := s2.StatusLine(); !ok || typ != "command" || cmd != "/bin/spindle statusline" {
		t.Fatal(typ, cmd, ok)
	}
}

func TestMissingFileAndBadFile(t *testing.T) {
	dir := t.TempDir()
	s, err := Load(filepath.Join(dir, "none.json"))
	if err != nil || s.HasAllow(AllowRule) {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte(`[1]`), 0o644)
	if _, err := Load(bad); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("err = %v", err)
	}
}

func TestHarnessStrings(t *testing.T) {
	if DisableHint("x@y") != "claude plugin disable x@y" ||
		strings.Join(MarketplaceAddArgs("/src"), " ") != "plugin marketplace add /src" ||
		strings.Join(InstallArgs(), " ") != "plugin install spindle@spindle" {
		t.Fatal("harness strings changed")
	}
	path := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(path, []byte(`{"statusLine":{"type":"command","command":"'/a b/spindle' statusline","refreshInterval":15}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(path)
	if !s.ShowsSpindle("/a b/spindle") || !s.UnsetStatusLineRefresh(DefaultRefreshSeconds) {
		t.Fatal("quoted exe or unset failed")
	}
	if _, ok := s.StatusLineRefresh(); ok {
		t.Fatal("refresh still set")
	}
}

func TestLegacyKeys(t *testing.T) {
	got := LegacyKeys(map[string]bool{
		"superpowers-custom@superpowers-custom": true, "superpowers@official": true,
		"superpowers-custom@synced": false, "superpowers-extra@x": true, "spindle@spindle": true,
	})
	want := []string{"superpowers-custom@superpowers-custom", "superpowers@official"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestSessionDir(t *testing.T) {
	d := t.TempDir()
	if got, ok := SessionDir([]byte(`{"cwd":"/nope","workspace":{"current_dir":"` + d + `"}}`)); !ok || got != d {
		t.Fatal(got, ok)
	}
	if got, ok := SessionDir([]byte(`{"cwd":"` + d + `"}`)); !ok || got != d {
		t.Fatal(got, ok)
	}
	for _, in := range []string{``, `not json`, `{"cwd":"rel"}`, `{"cwd":"/does/not/exist"}`} {
		if _, ok := SessionDir([]byte(in)); ok {
			t.Errorf("%q accepted", in)
		}
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement `settings.go` and `session.go`.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 9: Bounded command runner in `jobs` (for the statusline wrapper)

Spec §3.9 (wrapper: own process group, stop by recorded PID on timeout),
§3.5 (every signal path lives in `internal/jobs`). Tier: **Opus** (path
`internal/jobs`); it gets its own safety review (roadmap §4 rule 4).

```spindle-task
id = "9"
files = ["internal/jobs/bounded_unix.go", "internal/jobs/bounded_other.go", "internal/jobs/bounded_test.go"]
produces = ["jobs.RunBounded"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Bounded' ./internal/jobs/"
risk = ["process-control", "platform-specific"]
```

**Interfaces:**
- Consumes (existing, same package): `ownGroup(cmd *exec.Cmd)`,
  `signalGroup(pgid int, sig syscall.Signal) error` (refuses `pgid <= 1`),
  `procStart(pid int) string`.
- Produces:

```go
// RunBounded runs argv in its own process group, with env appended to the
// process environment and stdin fed from stdin. It returns stdout (stderr is
// discarded). When timeout passes or ctx ends, it sends SIGTERM to the
// recorded group, then SIGKILL after 200 ms, and returns what the command
// printed so far with a non-nil error.
func RunBounded(ctx context.Context, argv, env []string, stdin []byte, timeout time.Duration) ([]byte, error)
```

Decisions:
- `bounded_unix.go` (`//go:build unix`): `exec.Command(argv[0], argv[1:]...)`,
  `ownGroup(cmd)`. After `Start` succeeds, record `pgid := cmd.Process.Pid`
  and `start := procStart(pgid)`. A failed `Start` returns the error and
  signals nothing. Every signal goes through `signalGroup(pgid, sig)`, and
  only while `procStart(pgid) == start`; a pid or pgid `<= 1` is never
  signalled (the guard `signalGroup` already enforces). Never a name lookup.
- `bounded_other.go` (`//go:build !unix`): returns
  `nil, errors.New("jobs: bounded run needs a unix process group")`.
- The tests run under the package's existing TestMain (close-on-exec through
  `MarkCloseOnExec`, survivor check over `spawned`). Every spawned pid is
  registered with the existing `adopt(t, pid)` helper the moment it is known,
  and only a pid `> 1` is adopted or signalled.

- [ ] **Step 1: Write the failing tests** `internal/jobs/bounded_test.go`:

```go
//go:build unix

package jobs

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBoundedPassesStdinAndEnv(t *testing.T) {
	out, err := RunBounded(context.Background(),
		[]string{"/bin/sh", "-c", `cat; printf ' %s' "$BOUNDED_TEST"`}, []string{"BOUNDED_TEST=1"}, []byte("hello"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "hello 1" {
		t.Fatalf("out = %q", out)
	}
}

func TestBoundedTimeoutKillsGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	script := `sleep 20 & echo $! > ` + pidFile + `; printf partial; wait`
	start := time.Now()
	out, err := RunBounded(context.Background(), []string{"/bin/sh", "-c", script}, nil, nil, 500*time.Millisecond)
	b, rerr := os.ReadFile(pidFile)
	pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
	if rerr != nil || perr != nil || pid <= 1 {
		t.Fatalf("grandchild pid not recorded: %q (%v, %v)", b, rerr, perr)
	}
	p := adopt(t, pid) // registered at once: TestMain kills it by pid and start token if it leaks
	if err == nil || string(out) != "partial" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout not enforced")
	}
	if !waitUntil(2*time.Second, func() bool { return !p.alive() }) {
		t.Fatalf("grandchild %d survived the group kill", pid)
	}
}

func TestBoundedStartFailureSignalsNothing(t *testing.T) {
	if _, err := RunBounded(context.Background(), []string{"/nonexistent/binary"}, nil, nil, time.Second); err == nil {
		t.Fatal("no error for a missing binary")
	}
}
```

  `waitUntil`, `adopt` and `(*proc).alive` are existing helpers in this
  package's tests; read `jobs_test.go` and `tag_test.go` before you use them.
- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the task's test command — expect PASS; check that no
  `sleep 20` survives (`ps -o pid,args -C sleep`).
- [ ] **Step 5:** Write your report.

## Task 10: `spindle statusline [--wrapped --settings <path>]`

Spec §3.1, §3.9 (statusline). The wrapper is shared by every harness whose
statusline is a shell command, so this package names no harness; the
harness's stdin format reaches it through an injected function. Tier: Sonnet.

```spindle-task
id = "10"
files = ["internal/statusline/statusline.go", "internal/statusline/statusline_test.go", "cmd/spindle/cmd_statusline.go"]
produces = ["statusline.StatuslineCommand", "statusline.WrappedEnv"]
consumes = ["jobs.RunBounded", "claudecode.SessionDir", "status.FindRoot", "config.UserStatusline"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/statusline/"
risk = ["concurrency"]
```

**Interfaces:**
- Consumes: `jobs.RunBounded` (Task 9); `status.FindRoot` (Task 6);
  `status.Read`, `status.RenderLine`, `status.LineEnvFor`;
  `config.UserStatusline() ([]config.WrappedStatusline, error)` (Task 2);
  `jobs.MarkCloseOnExec` (tests). Only `cmd/spindle/cmd_statusline.go`
  imports `claudecode.SessionDir` (Task 8).
- Produces:

```go
// WrappedEnv is set to "1" in the wrapped command's environment.
const WrappedEnv = "SPINDLE_STATUS_WRAPPED"

// SessionDirFunc reads the harness's statusline stdin and returns the
// session's working directory.
type SessionDirFunc func(stdin []byte) (string, bool)

func StatuslineCommand(sessionDir SessionDirFunc) cli.Command // name "statusline"
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer,
	lookup func(string) (string, bool), cwd string, sessionDir SessionDirFunc) int
```

- `cmd/spindle/cmd_statusline.go`:
  `func init() { cli.Register(statusline.StatuslineCommand(claudecode.SessionDir)) }`.

Decisions:
- Stdin: read to EOF, at most 1 MB, for at most 500 ms (read in a goroutine;
  keep what arrived).
- Start dir: `sessionDir(stdin)` when `sessionDir != nil` and it returns ok,
  else `cwd`. Segment: `FindRoot(dir)` → `Read` → `RenderLine` with
  `LineEnvFor(lookup, true)` and `Color` forced true unless `NO_COLOR` is set.
  No root, a read error or an empty render: no segment.
- Plain mode: if `WrappedEnv` is set in `lookup`, print nothing (an outer
  wrapper prints the segment); else print the segment and a newline when it
  is non-empty. Exit 0.
- `--wrapped` needs `--settings <abs path>` (else usage, exit 2). The stored
  command is the **last** `config.UserStatusline()` entry whose `Settings`
  equals the flag. It reads the user file only, so a broken repo config never
  hides the user's statusline. An error or no entry means no wrapped command
  (segment only, and one stderr line
  `spindle statusline: no stored statusline for <path>`).
  With an entry: `out, _ := jobs.RunBounded(ctx, []string{"/bin/sh", "-c", cmd}, []string{WrappedEnv + "=1"}, stdin, 2*time.Second)`.
  Print `out` unchanged except: when a segment exists, trim one trailing `\n`
  from `out`, then print `out + "\x1b[0m " + segment + "\n"`; when `out` is
  empty, print the segment alone. Exit 0 when anything was printed, else 1.
- The test file has a TestMain that calls `jobs.MarkCloseOnExec()` before
  `m.Run` (the wrapped case spawns `/bin/sh`, which `RunBounded` bounds).

- [ ] **Step 1: Write failing tests** `internal/statusline/statusline_test.go`:

```go
package statusline

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/status"
)

func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()
	os.Exit(m.Run())
}

// fakeSessionDir reads {"dir": "..."}: a harness-neutral stand-in.
func fakeSessionDir(b []byte) (string, bool) {
	var v struct{ Dir string }
	if json.Unmarshal(b, &v) != nil || v.Dir == "" {
		return "", false
	}
	return v.Dir, true
}

func lookupOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func runRoot(t *testing.T) string {
	root := t.TempDir()
	snap := status.Snapshot{Schema: status.Schema, Run: "r", Active: true, Phase: "tasks",
		Percent: 40, Running: []string{"task-1/implement"}, Next: []string{}}
	if err := status.Write(root, snap); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestPlainUsesSessionDir(t *testing.T) {
	root := runRoot(t)
	var out bytes.Buffer
	stdin := strings.NewReader(`{"dir":"` + root + `"}`)
	code := Run(context.Background(), nil, stdin, &out, &bytes.Buffer{}, lookupOf(map[string]string{"COLUMNS": "40"}), t.TempDir(), fakeSessionDir)
	if code != 0 || out.String() != "⟳ 40% ▶1\n" {
		t.Fatalf("code %d out %q", code, out.String())
	}
}

func TestPlainSilentWhenWrappedOrNoRun(t *testing.T) {
	root := runRoot(t)
	var out bytes.Buffer
	Run(context.Background(), nil, strings.NewReader(""), &out, &bytes.Buffer{}, lookupOf(map[string]string{WrappedEnv: "1"}), root, fakeSessionDir)
	Run(context.Background(), nil, strings.NewReader(""), &out, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil)
	if out.Len() != 0 {
		t.Fatalf("out = %q", out.String())
	}
}

func TestWrappedAppendsSegmentLastEntryWins(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell")
	}
	root := runRoot(t)
	home := t.TempDir()
	settings := filepath.Join(home, "settings.json")
	cfg := filepath.Join(home, "spindle", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "[[statusline.wrapped]]\nsettings = \"" + settings + "\"\ncommand = \"printf old\"\n\n" +
		"[[statusline.wrapped]]\nsettings = \"" + settings + "\"\ncommand = \"printf 'model x\\\\n'\"\n"
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", home)
	var out bytes.Buffer
	code := Run(context.Background(), []string{"--wrapped", "--settings", settings}, strings.NewReader("{}"), &out, &bytes.Buffer{},
		lookupOf(map[string]string{"COLUMNS": "40", "NO_COLOR": "1"}), root, fakeSessionDir)
	if code != 0 || out.String() != "model x\x1b[0m ⟳ 40% ▶1\n" {
		t.Fatalf("code %d out %q", code, out.String())
	}
}

func TestWrappedNeedsSettings(t *testing.T) {
	if code := Run(context.Background(), []string{"--wrapped"}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, lookupOf(nil), t.TempDir(), nil); code != 2 {
		t.Fatalf("code %d", code)
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement `statusline.go` and `cmd/spindle/cmd_statusline.go`.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 11: `spindle install` (Claude Code route)

Spec §9 (show every change, consent, allow rule, statusline wiring),
§3.9 (wrap, never replace). This is the install layer: it may import the
Claude Code adapter, and every harness string comes from that adapter.
Tier: Sonnet.

```spindle-task
id = "11"
files = ["internal/install/install.go", "internal/install/install_test.go", "cmd/spindle/cmd_install.go"]
produces = ["install.InstallCommand"]
consumes = ["claudecode.Load", "claudecode.Settings", "claudecode.AllowRules", "claudecode.CLI", "claudecode.PluginKey", "claudecode.SettingsPath", "claudecode.LegacyKeys", "claudecode.DisableHint", "claudecode.MarketplaceAddArgs", "claudecode.InstallArgs", "claudecode.DefaultRefreshSeconds", "config.UserFile"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/install/"
risk = ["security"]
```

**Interfaces:**
- Consumes: Task 8 API (`Load`, `Settings` methods including `ShowsSpindle`,
  `SetStatusLineRefresh`, `DisableHint`, `MarketplaceAddArgs`, `InstallArgs`,
  `DefaultRefreshSeconds`); `config.UserFile` (Task 2).
- Produces: `func InstallCommand(claude func(ctx context.Context, stdout, stderr io.Writer) func(args ...string) error) cli.Command`
  (name `install`; cmd/spindle passes the harness CLI runner, nil when the
  CLI is not on PATH) and

```go
type Env struct {
	Getenv  func(string) string
	Home    string
	Exe     string                       // absolute path of this binary
	TTY     bool                         // stdin is a terminal
	In      io.Reader                    // consent answer
	Out     io.Writer
	Claude  func(args ...string) error   // runs the harness CLI; nil when it is not on PATH
}
type Options struct { DryRun, Yes bool; PluginDir string }
func Run(e Env, o Options) error
```

Decisions:
- Plan the changes first, print each as `+ <text>`, then apply only with
  consent: `--yes`, or `TTY` and an answer of `y`/`yes` to
  `apply these changes? [y/N] `. `--dry-run`, or no TTY without `--yes`:
  print and change nothing (last line `nothing changed; re-run with --yes to apply`).
  No planned change: print `spindle install: nothing to do`.
- `quote(s)` wraps s in single quotes; a `'` inside s is an error.
- Changes, in order:
  1. `+ allow <each missing rule of AllowRules> in <settings>: agents run these
     spindle commands without a prompt; spindle run, spindle install and
     spindle doctor --fix still prompt`, listing only the rules it adds.
  2. Statusline: none → `+ statusline: <quote(exe)> statusline`;
     `ShowsSpindle(exe)` → nothing; any other command →
     `+ wrap statusline <old command>`: append to `config.UserFile()` (create
     dirs) a literal block, never a rewrite of the file:
     `"\n[[statusline.wrapped]]\nsettings = " + tomlString(settings) + "\ncommand = " + tomlString(old) + "\n"`
     where `tomlString` is a TOML basic string (escape `\` and `"`, and
     control characters as `\uXXXX`). Then set the command to
     `<quote(exe)> statusline --wrapped --settings <quote(settings)>`.
     Readers take the last matching entry, so a reinstall that wraps again
     only appends. A non-command `statusLine` type: no change and
     `! statusline type <t> is not a command; left as is`.
  3. Refresh: when `SetStatusLineRefresh(claudecode.DefaultRefreshSeconds)`
     would change it (the user has no `refreshInterval`):
     `+ statusline refreshInterval <n> s: the statusline re-runs every <n> s, so an idle alert shows in a quiet session (undo: spindle doctor --fix statusline-refresh)`.
     A user value is never changed.
  4. Plugin: `PluginKey` not enabled → with `Claude != nil`:
     `+ claude <MarketplaceAddArgs(src)...>` and `+ claude <InstallArgs()...>`
     (`src` = `PluginDir`, else `stanlrt/spindle`), run through `Claude` on
     apply; with `Claude == nil`: print both as `! run: claude ...` lines.
  5. Legacy: for each `LegacyKeys(EnabledPlugins())`:
     `! <key> is enabled; spindle replaces it. Disable it: <DisableHint(key)>`
     (printed, never run).
- Before the first settings write, copy the settings file to
  `<settings>.spindle-backup` (only when that file does not exist yet).
- `cmd_install.go` flags: `--dry-run`, `--yes`, `--plugin-dir DIR`; `Exe` from
  `os.Executable` + `filepath.EvalSymlinks`; `Claude` = nil unless
  `exec.LookPath("claude")` succeeds (this wiring file may name the harness).

- [ ] **Step 1: Write failing tests** `internal/install/install_test.go`:

```go
package install

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
)

type fixture struct {
	home, settings string
	out            bytes.Buffer
	claude         [][]string
}

func newFixture(t *testing.T, settings string) *fixture {
	f := &fixture{home: t.TempDir()}
	f.settings = filepath.Join(f.home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(f.settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if settings != "" {
		if err := os.WriteFile(f.settings, []byte(settings), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(f.home, ".config"))
	return f
}

func (f *fixture) env(yes string) Env {
	return Env{
		Getenv: func(string) string { return "" }, Home: f.home, Exe: "/opt/bin/spindle",
		TTY: yes != "", In: strings.NewReader(yes), Out: &f.out,
		Claude: func(args ...string) error { f.claude = append(f.claude, args); return nil },
	}
}

func TestFreshInstallWithYes(t *testing.T) {
	f := newFixture(t, "")
	if err := Run(f.env(""), Options{Yes: true, PluginDir: "/src/spindle"}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	if !s.HasAllow(claudecode.AllowRule) {
		t.Error("allow rule missing")
	}
	if _, cmd, _ := s.StatusLine(); cmd != "'/opt/bin/spindle' statusline" {
		t.Errorf("statusline = %q", cmd)
	}
	if n, ok := s.StatusLineRefresh(); !ok || n != claudecode.DefaultRefreshSeconds {
		t.Errorf("refreshInterval = %d, %v", n, ok)
	}
	if !strings.Contains(f.out.String(), "spindle doctor --fix statusline-refresh") {
		t.Error("no refresh notice")
	}
	want := [][]string{claudecode.MarketplaceAddArgs("/src/spindle"), claudecode.InstallArgs()}
	if len(f.claude) != 2 || strings.Join(f.claude[0], " ") != strings.Join(want[0], " ") ||
		strings.Join(f.claude[1], " ") != strings.Join(want[1], " ") {
		t.Errorf("claude calls = %v, want %v", f.claude, want)
	}
}

func TestWrapAppendsAndKeepsUserFile(t *testing.T) {
	f := newFixture(t, `{"statusLine":{"type":"command","command":"node /h/line.js","refreshInterval":5},"enabledPlugins":{"superpowers-custom@superpowers-custom":true,"spindle@spindle":true}}`)
	user := filepath.Join(f.home, ".config", "spindle", "config.toml")
	if err := os.MkdirAll(filepath.Dir(user), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "# my settings\n[machine]\nmin_free_mb = 900\n"
	if err := os.WriteFile(user, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(f.env("y\n"), Options{}); err != nil {
		t.Fatal(err)
	}
	s, _ := claudecode.Load(f.settings)
	_, cmd, _ := s.StatusLine()
	want := "'/opt/bin/spindle' statusline --wrapped --settings '" + f.settings + "'"
	if cmd != want {
		t.Errorf("statusline = %q, want %q", cmd, want)
	}
	if n, _ := s.StatusLineRefresh(); n != 5 {
		t.Errorf("user refreshInterval changed to %d", n)
	}
	b, _ := os.ReadFile(user)
	if !strings.HasPrefix(string(b), orig) {
		t.Errorf("user config rewritten:\n%s", b)
	}
	entries, err := config.UserStatusline()
	if err != nil || len(entries) != 1 || entries[0].Command != "node /h/line.js" || entries[0].Settings != f.settings {
		t.Fatalf("entries = %+v, err %v", entries, err)
	}
	if _, _, err := config.Load(t.TempDir()); err != nil {
		t.Fatalf("user config no longer loads: %v", err)
	}
	if !strings.Contains(f.out.String(), claudecode.DisableHint("superpowers-custom@superpowers-custom")) {
		t.Errorf("no legacy hint in %s", f.out.String())
	}
	if _, err := os.Stat(f.settings + ".spindle-backup"); err != nil {
		t.Error("no backup")
	}
	if len(f.claude) != 0 {
		t.Errorf("plugin already enabled, claude called: %v", f.claude)
	}
}

func TestNoTTYWithoutYesChangesNothing(t *testing.T) {
	f := newFixture(t, `{}`)
	if err := Run(f.env(""), Options{}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f.settings)
	if string(b) != `{}` || !strings.Contains(f.out.String(), "nothing changed") {
		t.Fatalf("settings %s out %s", b, f.out.String())
	}
}

func TestReinstallIsNoop(t *testing.T) {
	f := newFixture(t, `{"permissions":{"allow":["Bash(spindle *)"]},"statusLine":{"type":"command","command":"'/opt/bin/spindle' statusline","refreshInterval":15},"enabledPlugins":{"spindle@spindle":true}}`)
	if err := Run(f.env(""), Options{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "nothing to do") {
		t.Fatalf("out = %s", f.out.String())
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 12: `spindle doctor` core

Spec §3.1, §9 (doctor reports broken or conflicting installs). The core
names no harness: harness adapters plug in checks and fixes (Task 24).
Tier: Haiku.

```spindle-task
id = "12"
files = ["internal/doctor/doctor.go", "internal/doctor/doctor_test.go"]
produces = ["doctor.Finding", "doctor.Check", "doctor.Fix", "doctor.Run", "doctor.DoctorCommand"]
consumes = ["state.SchemaError"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/doctor/"
risk = []
```

**Interfaces:**
- Consumes: `state.Active`, `(*state.Store).Load`, `state.ErrNoRun`,
  `state.SchemaError` (Task 1).
- Produces:

```go
// Finding is one doctor line: "warn: <Text>" or "ok: <Text>".
type Finding struct { Warn bool; Text string }
// Check is a harness adapter's checks for the repo at repoRoot ("" outside a repo).
type Check func(repoRoot string) []Finding
// Fix is a named repair the user runs with `spindle doctor --fix <Name>`.
type Fix struct { Name, Summary string; Run func(w io.Writer) error }

type Env struct { RepoRoot, Exe string }
// Run prints the core findings, then each check's, and returns 0 with no
// warning, 1 otherwise.
func Run(e Env, w io.Writer, checks ...Check) int
// DoctorCommand is `spindle doctor [--fix NAME]`. --fix runs that fix and
// exits 0 on success, 1 on its error; an unknown name lists the fix names
// and exits 2.
func DoctorCommand(checks []Check, fixes []Fix) cli.Command
```

Decisions (one line each, prefix `ok: ` or `warn: `):
- Core finding 1: `ok: spindle <Exe>`.
- Core finding 2 (only when `RepoRoot != ""`): `ErrNoRun` → nothing; a
  `SchemaError` or other load error → `warn: <error>`; else
  `ok: run <id> readable`.
- Then every check's findings, in order.
- `DoctorCommand` resolves `RepoRoot` with `gitx.Open(".")` (empty on error)
  and `Exe` with `os.Executable`.

- [ ] **Step 1: Write failing tests** `internal/doctor/doctor_test.go`:

```go
package doctor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/state"
)

func TestCoreAndCheckFindings(t *testing.T) {
	var out bytes.Buffer
	check := func(string) []Finding { return []Finding{{Text: "adapter fine"}, {Warn: true, Text: "adapter warns"}} }
	code := Run(Env{Exe: "/opt/spindle"}, &out, check)
	want := "ok: spindle /opt/spindle\nok: adapter fine\nwarn: adapter warns\n"
	if code != 1 || out.String() != want {
		t.Fatalf("code %d\n%s", code, out.String())
	}
	out.Reset()
	if code := Run(Env{Exe: "/opt/spindle"}, &out); code != 0 {
		t.Fatalf("no checks: code %d", code)
	}
}

func TestSchemaMismatchWarns(t *testing.T) {
	repo := t.TempDir()
	s, err := state.NewRun(repo, &state.RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "state.json"), []byte(`{"schema":9,"id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := Run(Env{RepoRoot: repo, Exe: "/opt/spindle"}, &out)
	if code != 1 || !strings.Contains(out.String(), "warn: run 20261214-000000-x uses state schema 9") {
		t.Fatalf("code %d\n%s", code, out.String())
	}
}

func TestFixFlag(t *testing.T) {
	ran := false
	fixes := []Fix{
		{Name: "ok-fix", Summary: "s", Run: func(io.Writer) error { ran = true; return nil }},
		{Name: "bad-fix", Summary: "s", Run: func(io.Writer) error { return errors.New("boom") }},
	}
	c := DoctorCommand(nil, fixes)
	var out, errb bytes.Buffer
	if code := c.Run(context.Background(), []string{"--fix", "ok-fix"}, &out, &errb); code != 0 || !ran {
		t.Fatalf("ok-fix: code %d ran %v", code, ran)
	}
	if code := c.Run(context.Background(), []string{"--fix", "bad-fix"}, &out, &errb); code != 1 {
		t.Fatalf("bad-fix: code %d", code)
	}
	if code := c.Run(context.Background(), []string{"--fix", "nope"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "ok-fix") {
		t.Fatalf("unknown fix: code %d stderr %q", code, errb.String())
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 24: Claude Code doctor checks and the refresh fix

Spec §9 (legacy check in doctor); roadmap §5 (doctor warns when
`superpowers-custom` or `superpowers` is enabled). Adapter side of Task 12.
Tier: Haiku.

```spindle-task
id = "24"
files = ["internal/harness/claudecode/doctor.go", "internal/harness/claudecode/doctor_test.go", "cmd/spindle/cmd_doctor.go"]
produces = ["claudecode.DoctorChecks", "claudecode.RefreshFix"]
consumes = ["doctor.Finding", "doctor.Check", "doctor.Fix", "doctor.DoctorCommand", "claudecode.LegacyKeys", "claudecode.SettingsFiles", "claudecode.DisableHint", "claudecode.DefaultRefreshSeconds"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'Doctor|RefreshFix' ./internal/harness/claudecode/"
risk = []
```

**Interfaces:**
- Consumes: Task 12 (`doctor.Finding`, `doctor.Check`, `doctor.Fix`,
  `doctor.DoctorCommand`); Task 8 (`SettingsFiles`, `SettingsPath`, `Load`,
  `EnabledPlugins`, `LegacyKeys`, `DisableHint`, `ShowsSpindle`,
  `StatusLineRefresh`, `UnsetStatusLineRefresh`, `PluginKey`,
  `DefaultRefreshSeconds`).
- Produces:

```go
func DoctorChecks(getenv func(string) string, home, exe string) doctor.Check
// RefreshFix is the fix "statusline-refresh": it removes statusLine.refreshInterval
// from the user settings only when it equals DefaultRefreshSeconds.
func RefreshFix(getenv func(string) string, home string) doctor.Fix
```

- `cmd/spindle/cmd_doctor.go`:
  `func init() { home, _ := os.UserHomeDir(); exe, _ := os.Executable(); cli.Register(doctor.DoctorCommand([]doctor.Check{claudecode.DoctorChecks(os.Getenv, home, exe)}, []doctor.Fix{claudecode.RefreshFix(os.Getenv, home)})) }`.

Decisions (`DoctorChecks(...)(repoRoot)` findings, in order):
- For each existing file in `SettingsFiles(getenv, home, repoRoot)` and each
  `LegacyKeys`: warn `<key> is enabled in <path>; spindle replaces it. Disable it: <DisableHint(key)>`.
- Plugin: `PluginKey` enabled in any of those files → ok
  `plugin spindle@spindle enabled`, else warn
  `plugin spindle@spindle is not enabled; run spindle install`.
- Statusline (user settings file): `ShowsSpindle(exe)` → ok
  `statusline shows spindle`, else warn
  `the statusline does not show spindle; run spindle install`.
- Refresh: `StatusLineRefresh()` equals `DefaultRefreshSeconds` → ok
  `statusline re-runs every <n> s (set by spindle install; undo: spindle doctor --fix statusline-refresh)`.
- `RefreshFix.Run`: `UnsetStatusLineRefresh(DefaultRefreshSeconds)`; when it
  changed something, `Save` and print `removed statusLine.refreshInterval from <path>`;
  else print `nothing to undo`.

- [ ] **Step 1: Write failing tests** `internal/harness/claudecode/doctor_test.go`:

```go
package claudecode

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/doctor"
)

func writeFile(t *testing.T, path, body string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func texts(fs []doctor.Finding) string {
	var b strings.Builder
	for _, f := range fs {
		if f.Warn {
			b.WriteString("warn: ")
		} else {
			b.WriteString("ok: ")
		}
		b.WriteString(f.Text + "\n")
	}
	return b.String()
}

func TestDoctorLegacyHonoursConfigDir(t *testing.T) {
	home, alt := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"enabledPlugins":{"superpowers@x":true}}`)
	writeFile(t, filepath.Join(alt, "settings.json"), `{"enabledPlugins":{"superpowers-custom@superpowers-custom":true,"superpowers-custom@synced":false}}`)
	getenv := func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return alt
		}
		return ""
	}
	s := texts(DoctorChecks(getenv, home, "/opt/spindle")(""))
	want := "warn: superpowers-custom@superpowers-custom is enabled in " + filepath.Join(alt, "settings.json") +
		"; spindle replaces it. Disable it: " + DisableHint("superpowers-custom@superpowers-custom")
	if !strings.Contains(s, want) {
		t.Fatalf("missing %q in\n%s", want, s)
	}
	if strings.Contains(s, "superpowers@x") || strings.Contains(s, "@synced") {
		t.Fatalf("read the default root or a disabled key:\n%s", s)
	}
}

func TestDoctorHealthyAndRefreshFix(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "settings.json")
	writeFile(t, path, `{"enabledPlugins":{"spindle@spindle":true},"statusLine":{"type":"command","command":"'/opt/spindle' statusline","refreshInterval":15}}`)
	getenv := func(string) string { return "" }
	s := texts(DoctorChecks(getenv, home, "/opt/spindle")(""))
	if strings.Contains(s, "warn:") || !strings.Contains(s, "spindle doctor --fix statusline-refresh") {
		t.Fatalf("unexpected findings:\n%s", s)
	}
	var out bytes.Buffer
	fix := RefreshFix(getenv, home)
	if fix.Name != "statusline-refresh" {
		t.Fatalf("name %q", fix.Name)
	}
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	st, _ := Load(path)
	if _, ok := st.StatusLineRefresh(); ok {
		t.Fatal("refreshInterval still set")
	}
	writeFile(t, path, `{"statusLine":{"type":"command","command":"x","refreshInterval":5}}`)
	out.Reset()
	if err := fix.Run(&out); err != nil || !strings.Contains(out.String(), "nothing to undo") {
		t.Fatalf("user value touched: %v %q", err, out.String())
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement `doctor.go` and `cmd/spindle/cmd_doctor.go`.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 13: `install.sh`, its test, README install section

Spec §9 (R1: build from source or `go install`); roadmap §5, §8. Tier: Haiku.

```spindle-task
id = "13"
files = ["install.sh", "tests/install_test.sh", "README.md", "scripts/check.sh"]
consumes = ["install.InstallCommand"]
test = "bash tests/install_test.sh"
risk = []
```

**Interfaces:**
- Consumes (Task 11): `spindle install [--dry-run] [--yes] [--plugin-dir DIR]`.
- Produces: `install.sh [--prefix DIR] [--dry-run] [--yes]`.

Decisions:
- `set -euo pipefail`. `prefix` = `--prefix`, else `$SPINDLE_PREFIX`, else
  `$HOME/.local/bin`; `mkdir -p "$prefix"` before the build. `go` missing:
  `install.sh: go is required (see go.mod for the version)`, exit 1.
- No machine rule ships to users: the script sets neither `GOFLAGS` nor
  `GOMAXPROCS` (the caller's environment passes through), and it takes a
  lock only when `SPINDLE_GO_LOCK` is non-empty (default empty): then, when
  `flock` exists, go commands run as `flock "$SPINDLE_GO_LOCK" go ...`.
- `scripts/check.sh` gains one last line, `bash tests/install_test.sh`, so
  CI and the controller's gate run the installer test.
- Inside a checkout (the script's dir has `go.mod` whose first line is
  `module github.com/stanlrt/spindle`): `go build -o "$prefix/spindle" ./cmd/spindle`
  from that dir; `--plugin-dir <that dir>` is passed on. Elsewhere:
  `GOBIN="$prefix" go install github.com/stanlrt/spindle/cmd/spindle@${SPINDLE_VERSION:-latest}`
  and no `--plugin-dir`.
- Then `"$prefix/spindle" install [--dry-run] [--yes] [--plugin-dir DIR]`.
  When `prefix` is not on `PATH`: `note: add <prefix> to PATH`.
- README: replace "Status: early design. Not usable yet." with an Install
  section: `git clone https://github.com/stanlrt/spindle && cd spindle && ./install.sh`;
  or `go install github.com/stanlrt/spindle/cmd/spindle@latest && spindle install`;
  then `spindle doctor`; disable the legacy plugin with
  `claude plugin disable superpowers-custom@superpowers-custom` (or
  `superpowers@<marketplace>`). Credit stays.

- [ ] **Step 1: Write the failing test** `tests/install_test.sh`:

```bash
#!/usr/bin/env bash
# Runs install.sh with a fake go and a fake spindle. Touches no real config.
set -euo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/fakebin" "$tmp/home"
cat > "$tmp/fakebin/go" <<'EOF'
#!/usr/bin/env bash
echo "go $*" >> "$FAKE_LOG"
if [ "$1" = build ]; then
  out="$3"
  printf '#!/usr/bin/env bash\necho "spindle $*" >> "$FAKE_LOG"\n' > "$out"
  chmod +x "$out"
fi
EOF
chmod +x "$tmp/fakebin/go"
export FAKE_LOG="$tmp/log" HOME="$tmp/home" SPINDLE_GO_LOCK=""
unset GOFLAGS GOMAXPROCS
PATH="$tmp/fakebin:/usr/bin:/bin" bash "$repo/install.sh" --prefix "$tmp/bin" --yes > "$tmp/out"
grep -qx "go build -o $tmp/bin/spindle ./cmd/spindle" "$tmp/log" || { echo "FAIL: build line"; cat "$tmp/log"; exit 1; }
grep -qx "spindle install --yes --plugin-dir $repo" "$tmp/log" || { echo "FAIL: install line"; cat "$tmp/log"; exit 1; }
grep -q "note: add $tmp/bin to PATH" "$tmp/out" || { echo "FAIL: PATH note"; exit 1; }
grep -q 'GOFLAGS\|GOMAXPROCS' "$repo/install.sh" && { echo "FAIL: install.sh sets Go machine flags"; exit 1; }
: > "$FAKE_LOG"
if PATH="/usr/bin:/bin" HOME="$tmp/home" bash -c 'command -v go' >/dev/null 2>&1; then
  echo "skip: real go on PATH, missing-go case not testable"
else
  if PATH="/usr/bin:/bin" bash "$repo/install.sh" --prefix "$tmp/bin" 2> "$tmp/err"; then echo "FAIL: ran without go"; exit 1; fi
  grep -q "go is required" "$tmp/err" || { echo "FAIL: missing-go message"; exit 1; }
fi
echo PASS
```

- [ ] **Step 2:** `bash tests/install_test.sh` — expect FAIL (no `install.sh`).
- [ ] **Step 3:** Write `install.sh` (`chmod +x`) and the README section.
- [ ] **Step 4:** `bash tests/install_test.sh` — expect `PASS`.
- [ ] **Step 5:** Write your report.

## Task 14: Templates package, `spindle template`, `question.md`

Spec §5.6, §4.8, §3.2 (report front matter); roadmap §8 item 2. Tier: Haiku.

```spindle-task
id = "14"
files = ["templates/templates.go", "templates/templates_test.go", "templates/question.md", "cmd/spindle/cmd_template.go"]
produces = ["templates.Names", "templates.Get", "templates.TemplateCommand"]
consumes = ["templates/implementer.md", "templates/fixer.md", "templates/task-reviewer.md", "templates/final-reviewer.md", "templates/refactor-reviewer.md", "templates/plan-reviewer.md", "templates/plan-consultant.md", "testutil.BannedNames"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./templates/"
risk = []
```

**Interfaces:**
- Consumes: the seven agent templates (Tasks 15–17, already committed);
  `testutil.BannedNames`, `testutil.ArgDigit` (Task 20); `cli.Command`;
  `report.Parse`, `report.Validate`; `ask.Parse`,
  `ask.Validate(q *Question) []error`; the model role and status constants.
- Produces:

```go
package templates

//go:embed *.md
var files embed.FS

// Names lists every template the engine names in `template:` lines, plus question.
var Names = []string{"implementer", "fixer", "plan-reviewer", "task-reviewer",
	"final-reviewer", "refactor-reviewer", "plan-consultant", "question"}

// Get returns the text of <name>.md. A name not in Names is an error:
// `unknown template "<name>" (known: implementer, fixer, ...)`.
func Get(name string) (string, error)

// TemplateCommand is `spindle template [<name>]`: no name lists Names, one
// per line; a known name prints its text; an unknown name prints Get's error
// and exits 1; more than one argument prints usage and exits 2.
func TemplateCommand() cli.Command
```

- The **report fence contract** (consumed by Tasks 15–17): every agent
  template holds exactly one fenced block with info string `report`
  containing a complete example report (`+++` TOML front matter, then a
  body) that passes `report.Parse` and `report.Validate` for its role.
  Templates that need to show a fence inside use a four-backtick outer fence.
- How agents get a template: the dispatch prompt (spindle loop skill, Task 21)
  says `run spindle template <template>`. The `template:` line in `next`
  output and the goldens stay unchanged.

`question.md` content (spec §5.6): when to ask (only real decisions); the
TOML keys (`id`, `question`, `context`, `[[option]]` with `label`,
`summary`, `pros`, `cons`, `recommended`, `why`, `[option.consequences]`
dimensions `user_experience`, `security`, `performance`, `cost`,
`maintenance`, `reversibility`); the rules (an open question has no options;
otherwise at least two; exactly one recommended, first, with `why`; at least
one dimension; at most 25 words per sentence; one idea per sentence; active
voice; context reads alone; technical detail only when the question is
about it); how to record it (`spindle ask <file> [--blocks <ids>]`, which
never blocks); the answer file (`+++` front matter with `choice = <n>` or
`note = "..."`, `accept = true` only for fix-wave or parent questions) and
`spindle done human/<id> answered --file <answer.md>`. One fenced `toml`
example that passes `ask.Validate`. ASD-STE100 credit line:
`Writing rules adapted from danyuchn/asd-ste100-skill (MIT).`

- [ ] **Step 1: Write the failing test** `templates/templates_test.go`:

```go
package templates

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/ask"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/report"
	"github.com/stanlrt/spindle/internal/testutil"
)

var (
	writer   = []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext, model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext}
	reviewer = []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
	roles    = map[string]struct {
		role     model.Role
		statuses []model.Status
		phrases  []string
	}{
		"implementer":       {model.RoleImplementer, writer, []string{"spindle run --step", "spindle ask", "Do not commit"}},
		"fixer":             {model.RoleFixer, writer, []string{"spindle run --step", "spindle ask", "Do not commit"}},
		"task-reviewer":     {model.RoleTaskReviewer, reviewer, []string{"Do not re-run", "[[declined]]"}},
		"final-reviewer":    {model.RoleFinalReviewer, reviewer, []string{"Do not re-run", "[[declined]]"}},
		"refactor-reviewer": {model.RoleRefactorReviewer, reviewer, []string{"[[declined]]"}},
		"plan-reviewer":     {model.RolePlanReviewer, []model.Status{model.StatusPass, model.StatusFixed, model.StatusNeedsHuman}, []string{"risk", "produces"}},
		"plan-consultant":   {model.RolePlanConsultant, []model.Status{model.StatusReplan, model.StatusGuidance, model.StatusNeedsHuman}, []string{"replan", "guidance"}},
	}
)

// fenced returns the bodies of fenced blocks whose info string is info. A
// fence of 3+ backticks closes only on a line of the same backtick run.
func fenced(text, info string) []string {
	var out []string
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		n := len(l) - len(strings.TrimLeft(l, "`"))
		if n < 3 {
			continue
		}
		open, tag := l[:n], strings.TrimSpace(l[n:])
		var body []string
		j := i + 1
		for ; j < len(lines) && strings.TrimSpace(lines[j]) != open; j++ {
			body = append(body, lines[j])
		}
		if tag == info {
			out = append(out, strings.Join(body, "\n")+"\n")
		}
		i = j
	}
	return out
}

func TestTemplate(t *testing.T) {
	for _, name := range Names {
		t.Run(name, func(t *testing.T) {
			text, err := Get(name)
			if err != nil {
				t.Fatal(err)
			}
			if m := testutil.BannedNames.FindString(text); m != "" {
				t.Errorf("names a product or harness: %q", m)
			}
			if testutil.ArgDigit.MatchString(text) {
				t.Error("contains $<digit>")
			}
			if name == "question" {
				blocks := fenced(text, "toml")
				if len(blocks) != 1 {
					t.Fatalf("%d toml blocks, want 1", len(blocks))
				}
				q, err := ask.Parse([]byte(blocks[0]))
				if err != nil {
					t.Fatal(err)
				}
				if errs := ask.Validate(q); len(errs) > 0 {
					t.Fatalf("example question invalid: %v", errs)
				}
				return
			}
			spec := roles[name]
			for _, p := range append([]string{"by the PID", "pkill"}, spec.phrases...) {
				if !strings.Contains(text, p) {
					t.Errorf("missing required phrase %q", p)
				}
			}
			blocks := fenced(text, "report")
			if len(blocks) != 1 {
				t.Fatalf("%d report blocks, want 1", len(blocks))
			}
			r, err := report.Parse(name, []byte(blocks[0]))
			if err != nil {
				t.Fatal(err)
			}
			if err := report.Validate(r, spec.role, spec.statuses); err != nil {
				t.Fatalf("example report invalid: %v", err)
			}
		})
	}
}

func TestAllNamesPresentAndNoExtras(t *testing.T) {
	for _, n := range Names {
		if _, err := os.Stat(n + ".md"); err != nil {
			t.Errorf("missing %s.md", n)
		}
	}
	md, _ := filepath.Glob("*.md")
	if len(md) != len(Names) {
		t.Errorf("files %v, want exactly Names", md)
	}
}

func TestGoldenNamesCovered(t *testing.T) {
	goldens, _ := filepath.Glob("../internal/engine/testdata/golden/*.txt")
	if len(goldens) == 0 {
		t.Fatal("no goldens found")
	}
	for _, g := range goldens {
		b, _ := os.ReadFile(g)
		for _, l := range strings.Split(string(b), "\n") {
			if name, ok := strings.CutPrefix(l, "template: "); ok {
				if _, err := Get(name); err != nil {
					t.Errorf("%s: %v", filepath.Base(g), err)
				}
			}
		}
	}
}

func TestGet(t *testing.T) {
	if _, err := Get("nope"); err == nil || !strings.Contains(err.Error(), `unknown template "nope"`) {
		t.Fatalf("err = %v", err)
	}
	if _, err := Get("question"); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateCommand(t *testing.T) {
	c := TemplateCommand()
	var out, errb bytes.Buffer
	if code := c.Run(context.Background(), nil, &out, &errb); code != 0 || strings.Fields(out.String())[0] != "implementer" {
		t.Fatalf("list: code %d out %q", code, out.String())
	}
	out.Reset()
	want, _ := Get("question")
	if code := c.Run(context.Background(), []string{"question"}, &out, &errb); code != 0 || out.String() != want {
		t.Fatalf("question: code %d", code)
	}
	if code := c.Run(context.Background(), []string{"nope"}, &out, &errb); code != 1 {
		t.Fatalf("unknown: code %d", code)
	}
	if code := c.Run(context.Background(), []string{"a", "b"}, &out, &errb); code != 2 {
		t.Fatalf("two args: code %d", code)
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Write `templates.go`, `question.md`, `cmd_template.go`.
- [ ] **Step 4:** Run the task's test command — expect PASS (Tasks 15–17
  are committed, so every test passes now). A template that fails its
  subtest goes back to its task as a finding; do not edit it here.
- [ ] **Step 5:** Write your report.

## Task 15: Writer templates: implementer, fixer

Spec §5.2 (implementer contract), §3.5 (processes), §4.6. Sources
(read-only): `/home/stan/Repos/System/superpowers-custom/skills/subagent-driven-development/implementer-prompt.md` and
`/home/stan/Repos/System/superpowers-custom/skills/subagent-driven-development/SKILL.md` ("The implementer contract"). Tier: Haiku.

```spindle-task
id = "15"
files = ["templates/implementer.md", "templates/fixer.md"]
test = "awk 'FNR==1{n[FILENAME]=0} /^```report$/{n[FILENAME]++} END{for(f in n) if(n[f]!=1) exit 1}' templates/implementer.md templates/fixer.md"
risk = []
```

**Interfaces:**
- Consumes: the Template contract section above (Task 14 pins it later).
- Produces: the two files.

Required content of `implementer.md`, in this order (port the fork's text,
then apply the transformations below):
1. Role and inputs: the dispatch gives a brief path and a report path. The
   brief is the requirements; its instruction-files section binds.
2. The rails (spec §5.2), each one line: `Do not commit`, stage, stash or
   change git state; own files only (the brief's file list); scoped tests
   only, never the whole suite or whole-repo lint; ask, don't guess
   (report `needs-context`); long commands, browsers and long-lived tools
   run through `spindle run --step <step id> -- <cmd>` (the step id is in
   the dispatch); use the worker count the brief or step prints; stop a
   process only by the PID you recorded or with `spindle stop`, never
   `pkill`, `killall` or a name pattern; no lingering jobs, shells or tagged
   processes at report time; ask the human only through `spindle ask`
   (template `question`); read-only search subagents only; advisor only
   when stuck.
3. TDD when the brief has test steps; self-review checklist (fork's,
   trimmed: completeness, enclosing unchanged code, YAGNI, real tests,
   pristine output).
4. Escalation: statuses `done`, `done-with-concerns`, `blocked-context`,
   `blocked-reasoning`, `blocked-design`, `needs-context`, with when to use
   each (design = two valid designs or a plan defect).
5. Report: the front matter keys `status`, `files_changed`, `tests` (exact
   commands and result tail; required for `done` and `done-with-concerns`),
   `concerns`; no `[[finding]]`. Then the body: what, TDD evidence, self-review.
   One `report` fenced example with `status = "done"`.
6. Return: the short form, under 15 lines (status, files, one test line,
   concerns, report path).

Transformations: drop the YAML-ish dispatch wrapper, the `[MODEL]` lines and
every placeholder in brackets; drop product names (`Claude Code's built-in
advisor` becomes `the advisor`); the controller commits, so say so once.

`fixer.md`: same rails and report; inputs differ: the brief's `## Inputs`
lists the review reports with open findings. Fix every critical and
important finding the inputs name, and minor ones the brief lists; touch
only files the findings cite or the task owns; re-run the tests that cover
the amended code and append the result to the report; a finding you judge
wrong is not silently skipped: report `done-with-concerns` with the reason.
One `report` example with `status = "done-with-concerns"` and one concern.

- [ ] **Step 1:** Run the task's test command — expect a non-zero exit
  (files missing).
- [ ] **Step 2:** Write both files. Check each against the Template contract
  by hand (report example statuses and keys, required phrases, banned
  names); Task 14's Go test enforces it in the next batch.
- [ ] **Step 3:** Run the task's test command — expect exit 0. Keep each file
  under 900 words (`wc -w`).
- [ ] **Step 4:** Write your report.

## Task 16: Reviewer templates: task, final, refactor

Spec §3.3 steps 4–5, §4.8, §3.10. Sources (read-only):
`/home/stan/Repos/System/superpowers-custom/skills/subagent-driven-development/task-reviewer-prompt.md`,
`/home/stan/Repos/System/superpowers-custom/skills/subagent-driven-development/refactor-reviewer-prompt.md`, and
`/home/stan/Repos/System/superpowers-custom/skills/requesting-code-review/` (final review). Tier: Haiku.

```spindle-task
id = "16"
files = ["templates/task-reviewer.md", "templates/final-reviewer.md", "templates/refactor-reviewer.md"]
test = "awk 'FNR==1{n[FILENAME]=0} /^```report$/{n[FILENAME]++} END{for(f in n) if(n[f]!=1) exit 1}' templates/task-reviewer.md templates/final-reviewer.md templates/refactor-reviewer.md"
risk = []
```

**Interfaces:**
- Consumes: the Template contract section above (Task 14 pins it later).
- Produces: three files.

Common content (all three): inputs (brief path, report path; the brief's
`## Review package` names the package file: stat, diff widened to the
enclosing function, binding instruction files); read-only on the checkout;
`Do not re-run` the implementer's tests: read the recorded evidence and the
controller's gate result, and run one focused test only for a named doubt
(spec §4.8, roadmap §4 rule 6); judge unspecified behaviour by what a
reasonable user expects (a crash on an unnamed input is not minor); list
what you decline to judge as `[[declined]]` with `path` and `reason`;
processes rail (background, stop by the PID, never `pkill`); report front
matter: `status` (`pass`, `pass-minor`, `fail`), `[[finding]]` with
`severity` (`critical`, `important`, `minor`), `path`, optional `line`,
optional `id` (echo the id when re-judging an open finding), `summary`; no
`files_changed`, `tests` or `concerns`. `pass` has no findings; `pass-minor`
has only minor ones; `fail` has a critical or important one. A rule broken
from an instruction file is important by default, cited as `path:line`.

- `task-reviewer.md`: the fork's Part 1 (spec compliance: missing, extra,
  misunderstood) and Part 2 (quality, tests, structure, new code inside old
  code); a re-review reads only the fix diff against the open findings
  (spec §3.10). Example: `fail` with one important finding.
- `final-reviewer.md`: whole-branch correctness review on the final tree:
  cross-task integration, contracts between tasks, error paths, the minor
  findings the run collected (the brief lists them). Example: `pass-minor`
  with one minor finding.
- `refactor-reviewer.md`: the fork's design lens (dead code by consumer
  grep, cross-task duplication, hardcodes the code derives, smells, implicit
  state machines: boolean-flag soup, status strings compared across files).
  Map the fork's hybrid rule onto spindle: mechanical or evidence-backed
  findings and local-scope opinions (files the branch changed, no exported
  interface change) are `[[finding]]` entries (the final fix wave clears
  every severity); major-scope opinions are `[[declined]]` entries with
  reason `major scope: <one line>` for the human; smells in untouched code
  are dropped. Example: `pass` with one `[[declined]]` entry.

- [ ] **Step 1:** Run the task's test command — expect a non-zero exit.
- [ ] **Step 2:** Write the three files (each under 900 words), each with a
  Return section (Template contract); check them against the contract.
- [ ] **Step 3:** Run the task's test command — expect exit 0.
- [ ] **Step 4:** Write your report.

## Task 17: Plan templates: plan reviewer, plan consultant

Spec §4.3, §4.5 (risk decision tests), §4.1, §4.2; roadmap §4 rules 7 and 8.
Source (read-only): `/home/stan/Repos/System/superpowers-custom/skills/subagent-driven-development/plan-reviewer-prompt.md`. Tier: Haiku.

```spindle-task
id = "17"
files = ["templates/plan-reviewer.md", "templates/plan-consultant.md"]
test = "awk 'FNR==1{n[FILENAME]=0} /^```report$/{n[FILENAME]++} END{for(f in n) if(n[f]!=1) exit 1}' templates/plan-reviewer.md templates/plan-consultant.md"
risk = []
```

**Interfaces:**
- Consumes: the Template contract section above (Task 14 pins it later).
- Produces: two files.

`plan-reviewer.md`: inputs (the brief names the plan path and the spec
pointer); read-only; search the repo for every new symbol, file and config
key. Findings, from the fork's five classes (duplication with existing code,
cross-task duplication, mandated defects, wrong boundary, gaps) plus:
- shared vocabulary: a symbol used by two or more tasks has exactly one
  producer in `produces`; a re-declared shared symbol is a finding;
- each leaf's `risk` list against the decision tests (`concurrency`,
  `process-control`, `security`, `parsing-semantics`,
  `cross-module-invariant`, `platform-specific`; quote each test from spec
  §4.5); a missing or unjustified tag is a finding whose summary carries the
  corrected list; `data-migration` is derived, never written;
- `consumes` edges name a symbol another task `produces` (phantom edges are
  findings);
- plan size: a plan much longer than the spec section it implements is a
  minor finding (cut code bodies first).
Statuses: `pass`; `fixed`: you found evidence-backed plan fixes; give each
as a finding with exact replacement text; the controller applies them, and
the engine runs the review once more;
`needs-human` (two valid readings change the design; write a question file
with template `question` and name it in the body). Findings use the
reviewer front matter; `path` is the plan file, `line` the task heading.
Example: `fixed` with one important finding (a risk tag fix).
Both files carry the processes rule: long commands in the background; stop
a process only by the PID you recorded, never `pkill`, `killall` or a name
pattern; stop every background shell before you report.

`plan-consultant.md`: input is a task that is blocked for a design reason or
that exhausted its ladder (the brief lists the task, its reports and
reviews). Decide one of: `replan` (the plan is wrong: write the corrected
plan section to the path the brief gives and summarize the change),
`guidance` (the plan is right: write the missing decision as numbered
instructions for the next writer), `needs-human` (a real decision: write a
question file). Front matter uses the reviewer schema with no findings.
Example: `guidance`.

- [ ] **Step 1:** Run the task's test command — expect a non-zero exit.
- [ ] **Step 2:** Write both files (each under 900 words), each with a
  Return section (Template contract); check them against the contract.
- [ ] **Step 3:** Run the task's test command — expect exit 0.
- [ ] **Step 4:** Write your report.

## Task 18: Claude Code plugin manifests and hooks config

Spec §9 (native plugin install, pickup), §3.6 invariants 5 and 7, §10.2.
Tier: Haiku.

```spindle-task
id = "18"
files = [".claude-plugin/plugin.json", ".claude-plugin/marketplace.json", "hooks/hooks.json"]
produces = ["hooks/hooks.json command strings"]
test = "python3 -c 'import json,sys; [json.load(open(f)) for f in sys.argv[1:]]' .claude-plugin/plugin.json .claude-plugin/marketplace.json hooks/hooks.json"
risk = []
```

**Interfaces:**
- Consumes: none.
- Produces: the hook command strings Task 19 tests.

Decisions (docs checked 2026-12-13: only `name` is required in
`plugin.json`; `hooks/hooks.json` wraps its events in `"hooks"`; a Stop or
PreToolUse hook that exits 2 feeds its stderr to the model; SessionStart
stdout is added to context):
- `plugin.json`: `{"name": "spindle", "description": "Deterministic workflow engine: plan review, cheap implementers, strong reviewers, one committing controller.", "version": "0.1.0", "author": {"name": "stanlrt"}, "homepage": "https://github.com/stanlrt/spindle", "repository": "https://github.com/stanlrt/spindle", "license": "MIT"}`.
- `marketplace.json`: `{"name": "spindle", "owner": {"name": "stanlrt"}, "plugins": [{"name": "spindle", "source": "./", "description": "<same as plugin.json>", "version": "0.1.0"}]}`.
- `hooks.json`:

```json
{
  "hooks": {
    "SessionStart": [
      {"matcher": "startup|resume|clear|compact",
       "hooks": [{"type": "command", "command": "\"${CLAUDE_PLUGIN_ROOT}/hooks/run-hook\" session-start"}]}
    ],
    "Stop": [
      {"hooks": [{"type": "command", "command": "\"${CLAUDE_PLUGIN_ROOT}/hooks/run-hook\" stop"}]}
    ],
    "PreToolUse": [
      {"matcher": "AskUserQuestion",
       "hooks": [{"type": "command", "command": "\"${CLAUDE_PLUGIN_ROOT}/hooks/run-hook\" check-ask"}]}
    ]
  }
}
```

The test command uses python3 only as a JSON syntax check during
implementation (no Python ships); Task 19's Go test pins the content.

- [ ] **Step 1:** Write the three files.
- [ ] **Step 2:** Run the task's test command — expect no output, exit 0.
- [ ] **Step 3:** Write your report.

## Task 19: Hook script, binary shim, hook tests

Spec §3.6 (invariants 5 and 7: `check` blocks a turn end while a step is
ready; `check-ask` refuses the blocking question tool; both fail open), §9
(shim on the plugin PATH). Tier: Haiku.

```spindle-task
id = "19"
files = ["hooks/run-hook", "bin/spindle", "hooks/hooks_test.go"]
consumes = ["hooks/hooks.json command strings", "skills/using-spindle/SKILL.md"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./hooks/"
risk = ["cross-module-invariant"]
```

**Interfaces:**
- Consumes: `hooks/hooks.json` (Task 18); `skills/using-spindle/SKILL.md`
  (Task 20); `spindle check` (exit 2 with ready steps on stdout, 0 otherwise,
  1 on error; writes nothing); `spindle check-ask` (exit 2 with the reason on
  stderr; 0 otherwise; fails open); `spindle status --brief`.
- Produces: `bin/spindle` (on the plugin's Bash PATH while the plugin is
  enabled) and `hooks/run-hook <session-start|stop|check-ask>`.

Decisions:
- `bin/spindle` (bash): find the real binary: each `PATH` entry's `spindle`
  that is executable and whose `realpath` differs from the shim's own
  `realpath`; then `$HOME/.local/bin/spindle`, then `$HOME/go/bin/spindle`.
  Found: `exec` it with `"$@"`. Not found: stderr
  `spindle: binary not found; run install.sh from a spindle checkout, or go install github.com/stanlrt/spindle/cmd/spindle@latest`,
  exit 127. It downloads nothing.
- `hooks/run-hook` (bash, `set -u`, no `-e`): `root` = the script's dir's
  parent; `spindle="$root/bin/spindle"`. Every mode first reads and discards
  stdin (`cat >/dev/null`).
  - `stop`: `out="$("$spindle" check 2>&1)"; rc=$?`. `rc == 2`: print to
    stderr `spindle: steps are ready. Run spindle next and act on every step before you end the turn.`
    then `$out`; exit 2. Any other rc (0, 1, 127): exit 0 (fail open).
  - `check-ask`: `"$spindle" check-ask` (its stderr passes through);
    `rc == 2` → exit 2; else exit 0.
  - `session-start`: print `skills/using-spindle/SKILL.md` without its front
    matter (lines between the first two `---` lines dropped); then, when
    `"$spindle" status --brief 2>/dev/null` prints anything, a blank line,
    `Current spindle run:` and that output. With the binary missing, end with
    `spindle binary not found: run install.sh.` Exit 0 always.
  - Any other mode: stderr usage, exit 0.
- Both scripts are executable (`chmod +x`).
- `hooks/hooks_test.go` is a test-only package (`package hooks`); it builds
  a fake `spindle` script per case in `t.TempDir()`.

- [ ] **Step 1: Write the failing test** `hooks/hooks_test.go`:

```go
package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/jobs"
)

// TestMain: no hook child inherits a lock fd from the shell that ran go test.
// Every child is a direct exec.Cmd that the test waits for, so none outlives it.
func TestMain(m *testing.M) {
	jobs.MarkCloseOnExec()
	os.Exit(m.Run())
}

// fakeSpindle writes a spindle script that prints its args to stdout, a
// line to stderr, and exits with rc.
func fakeSpindle(t *testing.T, rc string) string {
	dir := t.TempDir()
	script := "#!/usr/bin/env bash\necho \"fake $*\"\necho \"fake-err $*\" >&2\nexit " + rc + "\n"
	if err := os.WriteFile(filepath.Join(dir, "spindle"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runHook(t *testing.T, pathDir, mode string) (int, string, string) {
	cmd := exec.Command("bash", "run-hook", mode)
	cmd.Env = []string{"PATH=" + pathDir + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	cmd.Stdin = strings.NewReader(`{"stop_hook_active":false}`)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errb.String()
}

func TestStopBlocksOnReadyAndFailsOpen(t *testing.T) {
	code, _, errOut := runHook(t, fakeSpindle(t, "2"), "stop")
	if code != 2 || !strings.Contains(errOut, "steps are ready") || !strings.Contains(errOut, "fake check") {
		t.Fatalf("rc 2: code %d stderr %q", code, errOut)
	}
	for _, rc := range []string{"0", "1"} {
		if code, _, _ := runHook(t, fakeSpindle(t, rc), "stop"); code != 0 {
			t.Errorf("check rc %s: hook code %d, want 0", rc, code)
		}
	}
	if code, _, _ := runHook(t, t.TempDir(), "stop"); code != 0 {
		t.Errorf("missing binary: code %d, want 0", code)
	}
}

func TestCheckAsk(t *testing.T) {
	code, _, errOut := runHook(t, fakeSpindle(t, "2"), "check-ask")
	if code != 2 || !strings.Contains(errOut, "fake-err check-ask") {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	if code, _, _ := runHook(t, t.TempDir(), "check-ask"); code != 0 {
		t.Fatalf("missing binary: code %d", code)
	}
}

func TestSessionStartPrintsBootstrap(t *testing.T) {
	code, out, _ := runHook(t, fakeSpindle(t, "0"), "session-start")
	if code != 0 || strings.HasPrefix(out, "---") || !strings.Contains(out, "spindle next") {
		t.Fatalf("code %d out %q", code, out)
	}
	if !strings.Contains(out, "Current spindle run:\nfake status --brief") {
		t.Fatalf("no status digest in %q", out)
	}
}

func TestShimSkipsItself(t *testing.T) {
	shimDir, _ := filepath.Abs("../bin")
	cmd := exec.Command(filepath.Join(shimDir, "spindle"), "version")
	cmd.Env = []string{"PATH=" + shimDir + ":" + fakeSpindle(t, "0") + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "fake version" {
		t.Fatalf("out %q err %v", out, err)
	}
}

func TestHooksJSON(t *testing.T) {
	b, err := os.ReadFile("hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct{ Type, Command string }
		}
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"SessionStart": "session-start", "Stop": "stop", "PreToolUse": "check-ask"}
	for event, mode := range want {
		groups := doc.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 ||
			groups[0].Hooks[0].Command != `"${CLAUDE_PLUGIN_ROOT}/hooks/run-hook" `+mode {
			t.Errorf("%s: %+v", event, groups)
		}
	}
	if doc.Hooks["PreToolUse"][0].Matcher != "AskUserQuestion" {
		t.Error("PreToolUse matcher is not AskUserQuestion")
	}
	var plugin struct{ Name string }
	pb, _ := os.ReadFile("../.claude-plugin/plugin.json")
	if json.Unmarshal(pb, &plugin); plugin.Name != "spindle" {
		t.Errorf("plugin name %q", plugin.Name)
	}
}
```

- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Write both scripts.
- [ ] **Step 4:** Run the task's test command — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 20: Skill `using-spindle` and the skill lint

Spec §5.1 (bootstrap, about 200 words, no shouting), §5 (CI lint rejects
`$<digit>`; skills under about 500 words), principle 8. Tier: Haiku.

```spindle-task
id = "20"
files = ["skills/using-spindle/SKILL.md", "skills/skills_test.go", "internal/testutil/banned.go"]
produces = ["skills.TestSkills", "testutil.BannedNames", "testutil.ArgDigit"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'TestSkills/using-spindle' ./skills/"
risk = []
```

**Interfaces:**
- Consumes: none.
- Produces: `TestSkills` (one subtest per directory holding `SKILL.md`), and
  `internal/testutil/banned.go`, the one copy of the lint patterns:

```go
package testutil

import "regexp"

// BannedNames matches product, harness and model names and stack commands
// that shipped skill and template text must not contain.
var BannedNames = regexp.MustCompile(`(?i)\b(superpowers|claude|codex|gemini|antigravity|copilot|opencode|pytest|jest|vitest|npm|react|django|haiku|sonnet|opus|gpt-[0-9.]+|go test|cargo|AskUserQuestion)\b`)

// ArgDigit matches $<digit>, which harnesses substitute in skill text.
var ArgDigit = regexp.MustCompile(`\$[0-9]`)
```

  There is no test for which skills exist (that would be red until batch 3);
  acceptance step 1 lists them.

`using-spindle/SKILL.md` front matter: `name: using-spindle`,
`description: Use when starting any session in a repository, before any code change, plan, review or question to the user`.
Body (at most 250 words, present tense, calm): spindle decides every
mechanical choice (order, models, checks, commits); you judge. Entry points:
a code change with a clear scope → `spindle new --quick <type> <slug>`, write
the one-task plan, then the spindle loop skill; larger work → the
writing-plans skill; an active run (`spindle status`) → the spindle loop
skill. Questions to the user go through `spindle ask` (template
`question`), never a blocking question tool while work is ready. Never pick
a model, a batch or a test scope yourself: `spindle next` prints them. Show
the user `spindle status` when they ask for progress.

- [ ] **Step 1: Write the failing test** `skills/skills_test.go`:

```go
package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/testutil"
)

var (
	limits = map[string]int{"using-spindle": 250}
)

const defaultLimit = 500

func TestSkills(t *testing.T) {
	dirs, _ := filepath.Glob("*/SKILL.md")
	for _, path := range dirs {
		name := filepath.Dir(path)
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			text := string(b)
			parts := strings.SplitN(text, "---\n", 3)
			if len(parts) != 3 || parts[0] != "" {
				t.Fatal("no front matter between --- lines")
			}
			fm, body := parts[1], parts[2]
			if !strings.Contains(fm, "name: "+name+"\n") {
				t.Errorf("front matter name is not %q", name)
			}
			if !strings.Contains(fm, "description: Use when ") {
				t.Error(`description must start with "Use when "`)
			}
			limit := defaultLimit
			if l, ok := limits[name]; ok {
				limit = l
			}
			if n := len(strings.Fields(body)); n > limit {
				t.Errorf("%d words, limit %d", n, limit)
			}
			if testutil.ArgDigit.MatchString(text) {
				t.Error("contains $<digit> (harnesses substitute skill arguments)")
			}
			if m := testutil.BannedNames.FindString(text); m != "" {
				t.Errorf("names a product or harness: %q", m)
			}
		})
	}
}

```

- [ ] **Step 2:** Run the task's test command with `-v` — expect no
  `using-spindle` subtest in the output (the skill file is missing).
- [ ] **Step 3:** Write the skill.
- [ ] **Step 4:** Run the task's test command — expect PASS with the
  `using-spindle` subtest listed (`-v`).
- [ ] **Step 5:** Write your report.

## Task 21: Skill `spindle` (the loop)

Spec §5.1 (spindle loop: `next`/`done`, implementer contract, file
handoffs), §3.1, §3.5, §3.6, §4.6, §5.6; roadmap §4 rule 11. Tier: Haiku.

```spindle-task
id = "21"
files = ["skills/spindle/SKILL.md"]
consumes = ["skills.TestSkills", "templates.TemplateCommand", "engine.searchSection"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'TestSkills/spindle$' ./skills/"
risk = []
```

**Interfaces:**
- Consumes: `TestSkills` (Task 20); `spindle template <name>` (Task 14);
  the `next` block format (`STEP`, `kind`, `role`, `model`, `effort`,
  `advisor`, `resume`, `template`, `brief`, `report`, `run`, `workers`,
  `reason`, `deadline`, `done`, `statuses`; `WAIT` and `DONE`).
- Produces: the skill.

Front matter: `name: spindle`,
`description: Use when a spindle run is active, after spindle start, or when spindle next prints steps`.
Body (at most 500 words), one path, no branching rules the engine computes:
1. Start: `spindle plan check <plan>` until it prints `ok`, then
   `spindle start <plan>` (`--quick` for a one-task plan).
2. Loop: run `spindle next`. Act on every `STEP` block in the order printed,
   in parallel where the harness allows:
   - `kind: agent`, role other than `controller`: dispatch one subagent with
     the printed `model` and `effort` (advisor on only when `advisor: true`;
     resume the agent named by `resume` when it is not `-`). The prompt is
     exactly: the step id; `Run spindle template <template> and follow it.`;
     `Brief: <brief>`; `Report: <report>`. Paste nothing else.
   - role `controller`: do the step yourself, as the brief says.
   - `kind: command`: run the `run:` line as printed; the engine records the
     result.
   - `kind: human`: write a question with `spindle template question`, run
     `spindle ask`, keep going on other steps.
   - `kind: control`: run the printed command (`spindle stop <job>`, or chase
     the late agent).
   - `WAIT`: wait for the named agents or jobs; then run `spindle next` again.
     A line with `(idle: ...)` names a job that uses no CPU and prints
     nothing: tell the user what it waits on; when the lock holder is inside
     this job, stop it with `spindle stop <job>` and report the cause.
   - A brief with a `## Context (controller search)` section: search the
     code first and write the `file:line` findings under that heading before
     you dispatch.
   - `DONE`: the run is finished.
3. When an agent returns: read only its short form; check that it left no
   background shell or tagged process (`spindle jobs`); then run the printed
   `done:` line with its agent id and token counts. Never paste a report
   into your context; `spindle done` reads the front matter. When the short
   form lists `[[declined]]` entries, rule on each: fix it in the next fix
   wave, or tell the user when it is major scope.
4. Never end a turn while `spindle check` exits 2. Never use a blocking
   question tool while steps are ready: use `spindle ask`.
5. Commits, model choice, batching, test scope and escalation are engine
   work: do not do them by hand.
6. A refusal from `done` (live job, leftover process, bad report) names the
   fix: apply it and run `done` again.

- [ ] **Step 1:** Run the task's test command with `-v` — expect no
  `spindle` subtest (file missing).
- [ ] **Step 2:** Write the skill.
- [ ] **Step 3:** Run the task's test command with `-v` — expect PASS with
  the `spindle` subtest listed.
- [ ] **Step 4:** Write your report.

## Task 22: Skill `writing-plans`

Spec §5.1 (writing-plans rewrite), §4.1, §4.2, §4.5, §13.1 B; roadmap §4
rules 7 and 8. Source (read-only): `/home/stan/Repos/System/superpowers-custom/skills/writing-plans/SKILL.md`. Tier: Haiku.

```spindle-task
id = "22"
files = ["skills/writing-plans/SKILL.md"]
consumes = ["skills.TestSkills"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'TestSkills/writing-plans$' ./skills/"
risk = []
```

**Interfaces:**
- Consumes: `TestSkills` (Task 20); the plan format parsed by
  `internal/plan` (see engine-core plan "Plan file format").
- Produces: the skill.

Front matter: `name: writing-plans`,
`description: Use when a change needs more than one task, or spindle sends a quick task to plan mode`.
Body (at most 500 words):
1. Paths: `spindle new <type> <slug>` prints the spec and plan paths; never
   pick a path.
2. Preamble: a `Spec:` pointer, a `Goal:` line, one `spindle-run` block
   (`type`, `slug`), a shared-symbols table (every symbol two or more tasks
   use, with its one producer).
3. Tasks: `## Task N: <title>` (children `### Task N.M`, depth at most 3);
   one `spindle-task` block per task with `id`, `files`, `produces`,
   `consumes` (symbols), `test` (scoped command), `risk` (every leaf;
   `risk = []` for none). Parents carry only `integration_test`. Siblings
   own disjoint files. Show one complete example inside a four-backtick
   outer fence; its `test` value is `make test` (no stack command: the lint
   bans them).
4. Risk tags: list the six tags with their one-line decision tests (spec
   §4.5); never write `data-migration`.
5. Content per task: decisions, not code (signatures, values, files,
   behaviour); code bodies only for algorithms the signature and tests do
   not fix. A Review Focus line with at most 5 implied edge cases, each
   pinned by a test. No commit steps; the engine commits.
6. Split only when a leaf fails the size check; never split as much as
   possible.
7. Proportion: a plan much longer than its spec is a warning; cut code
   first.
8. Finish: run `spindle plan check <plan>` until it prints `ok`, then
   `spindle start <plan>` and follow the spindle loop skill. No approval
   stop.

- [ ] **Step 1:** Run the task's test command with `-v` — expect no
  `writing-plans` subtest.
- [ ] **Step 2:** Write the skill.
- [ ] **Step 3:** Run the task's test command with `-v` — expect PASS with
  the subtest listed.
- [ ] **Step 4:** Write your report.

## Task 23: Briefs carry the nested-search rule

Spec §10.3 (`nested_search`), D12, §10.1. Tier: **Opus** (path
`internal/engine`, user decision 4).

```spindle-task
id = "23"
files = ["internal/engine/record.go", "internal/engine/brief_search_test.go"]
produces = ["engine.searchSection"]
consumes = ["config.HarnessCaps"]
test = "GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 -run 'BriefSearch' ./internal/engine/"
risk = ["cross-module-invariant"]
```

**Interfaces:**
- Consumes (Task 2): `func (c *Config) HarnessCaps(harness string) HarnessCaps`
  — read as `p.cfg.HarnessCaps(p.cfg.Harness).NestedSearch`, never the
  `[capabilities]` field directly (the seams PR changes only the accessor).
- Produces: `func searchSection(nested bool) string` (unexported) and its two
  texts, which the spindle loop skill (Task 21) names:
  - true: `## Search\n\nYou may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews.`
  - false: `## Context (controller search)\n\nDo not start subagents. The controller searched the code before dispatch; its file:line findings follow.`

Decisions:
- `writeBrief` adds `searchSection(...)` to every agent brief whose role is
  not `controller` (implementer, fixer, every reviewer, plan reviewer, plan
  consultant), after `## Inputs` and **before** `## Review package`, so the
  review package stays the last section (`engine_test.go` reads the package
  path from everything after that heading).
- `next` output does not change, so goldens stay byte-identical.

- [ ] **Step 1: Write the failing test** `internal/engine/brief_search_test.go`:

```go
package engine

import "testing"

func TestBriefSearchSection(t *testing.T) {
	on := searchSection(true)
	off := searchSection(false)
	if on != "## Search\n\nYou may start read-only search subagents. Each returns file:line findings only. A search subagent never writes files, runs builds or reviews." {
		t.Fatalf("on = %q", on)
	}
	if off != "## Context (controller search)\n\nDo not start subagents. The controller searched the code before dispatch; its file:line findings follow." {
		t.Fatalf("off = %q", off)
	}
}
```

  Add `TestBriefSearchInWrittenBrief` to the same file: start a quick run
  with the package's existing engine test helpers (read `engine_test.go`;
  the plan-review brief is the first agent step), read the brief path from
  the decision, and assert it contains `searchSection(true)` under the
  default config (harness `claude-code`); then with a repo
  `.spindle/spindle.toml` holding `[capabilities]\nnested_search = false`,
  start a new run and assert the `## Context (controller search)` text.
- [ ] **Step 2:** Run the task's test command — expect FAIL.
- [ ] **Step 3:** Implement in `record.go`.
- [ ] **Step 4:** Run the task's test command, then
  `GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test -count=1 ./internal/engine/`
  once in the background — expect PASS.
- [ ] **Step 5:** Write your report.

## Task 25: Spec edits for the readings this PR changes

Roadmap §4 rule 1 (one batched spec edit). Open readings 1, 2, 5 and 15
amend spec §3.1 and §3.9. Tier: Haiku.

```spindle-task
id = "25"
files = ["docs/specs/2026-12-13-spindle-design.md"]
test = "grep -q 'spindle template <name>' docs/specs/2026-12-13-spindle-design.md && grep -q -- '--wrapped --settings' docs/specs/2026-12-13-spindle-design.md && grep -q 'idle' docs/specs/2026-12-13-spindle-design.md"
risk = []
```

**Interfaces:**
- Consumes: none (text only; the plan's decisions are the source).
- Produces: the amended spec.

Edits (present tense, one idea per sentence; change nothing else):
- §3.1 table: `spindle statusline [--wrapped --settings <path>]`; add rows
  `spindle template <name>` (print an agent prompt template) and
  `spindle doctor [--fix <name>]` (report; `--fix` runs a named repair a
  harness adapter offers).
- §3.9 status file: replace "`check`, `status` and job supervisors never
  write the file" with: `check` and `status` never write it; a job
  supervisor patches only `alert`, for an idle job, under the status lock
  with a 500 ms bound; the job record is the source of truth, and every
  pass derives the same alert from it.
- §3.9 `alert`: the order is needs-you, idle, late, queued. An idle job uses
  no CPU time and prints no output for `[deadlines] idle_minutes` (default
  10, 0 off; Linux only). Its reason names what the job waits on: a lock
  wait and its holder (inside or outside the job), or each leaf's kernel
  wait channel.
- §3.9 statusline layout: `⌛ idle: <reason>` / `⌛ idle` (ASCII `~`),
  yellow.
- §3.9 wrapper: the installer writes `--wrapped --settings <settings path>`;
  the wrapper uses the last stored entry for that path and reads only the
  user file. Where the harness statusline re-renders only on events, the
  installer sets a refresh interval when the user has none (default 15 s),
  says so, and `spindle doctor --fix statusline-refresh` removes it.
- §6 config block: add `idle_minutes = 10` under a `[deadlines]` comment
  line, and `nested_search = true` under `[capabilities]` with the comment
  "read through one accessor; per-harness tables later".

- [ ] **Step 1:** Run the task's test command — expect a non-zero exit.
- [ ] **Step 2:** Make the edits.
- [ ] **Step 3:** Run the task's test command — expect exit 0.
- [ ] **Step 4:** Write your report.

---

## Acceptance (controller, after the last batch, before the PR)

Roadmap §8 lists the Claude Code hook behaviour as unverified; this is the
first acceptance check. Run it by hand in a scratch repo, not in this
worktree, with a binary built from this branch into a temp prefix.

1. Gate: `bash scripts/check.sh` on a scratch worktree of HEAD (it takes the
   Go lock itself and now runs `tests/install_test.sh`). Green. `ls
   skills/*/SKILL.md` lists `spindle`, `using-spindle` and `writing-plans`.
2. Install, with this machine's rules passed in (the script ships none):
   `SPINDLE_GO_LOCK=/tmp/go-heavy.lock GOFLAGS=-p=1 GOMAXPROCS=2 ./install.sh --prefix <tmp>/bin --dry-run`
   prints the planned
   changes and changes nothing; with `--yes`, run with both
   `CLAUDE_CONFIG_DIR=<tmp>/claude` (a copy of the real settings) and
   `XDG_CONFIG_HOME=<tmp>/xdg`, so the real user config is never written;
   the settings gain the allow rules, the wrapped statusline and
   `refreshInterval` 15 (with the notice), and the user config gains the
   `[[statusline.wrapped]]` block with its earlier content intact.
   `spindle doctor --fix statusline-refresh` removes the refresh again.
3. `spindle doctor` warns about `superpowers-custom@superpowers-custom`
   while it is enabled, and stops warning after
   `claude plugin disable superpowers-custom@superpowers-custom`.
4. In a Claude Code session with the plugin enabled: SessionStart shows the
   using-spindle text; with a quick run that has a ready step, ending the
   turn is blocked with the ready steps; with an agent step running, the
   question tool is refused with "ask through spindle ask"; the statusline
   shows the wrapped line plus the spindle segment; `command -v spindle` in
   the session's shell resolves (the plugin's `bin/spindle` shim or the
   installed binary).
5. Idle alert: set `[deadlines] idle_minutes = 1` in the scratch repo's
   `.spindle/spindle.toml`; in the scratch run, start
   `spindle run --step <id> -- flock F bash -c 'flock F sleep 120'` (F a
   scratch file, never `/tmp/go-heavy.lock`); within about 90 s, without
   running `spindle next`, the statusline shows `⌛ idle` (the reason shows
   only when the harness passes a `COLUMNS` of 80 or more), and
   `spindle next` shows the job's wait line with
   `(idle: ... held by pid <n> (flock), inside this job)`. Stop the job with
   `spindle stop <job>` (by its recorded PID). The alert clears.
6. Record each result, pass or fail, in `.superpowers/sdd/progress.md`; a
   failed hook fact becomes an issue and an Open-readings update before the
   PR.

## Open readings

Decisions the spec and roadmap leave open, taken as reversible defaults:

1. **Supervisors patch `status.json` (amends spec §3.9; Task 25 edits the
   spec).** The roadmap row requires an idle alert while no pass runs (the
   41-minute case had none). The job record is the source of truth
   (`Job.Idle`). The supervisor patches only the `alert` key, under
   `status.json.lock` with a 500 ms bound; the engine's `Write` takes the
   same lock (2 s bound). OnIdle re-runs on every sample while the job is
   idle, and equal writes are skipped, so a pass that wrote a stale snapshot
   is repaired within one sample (30 s). The graph derives the same alert
   through `graph.IdleReason`.
2. **New alert kind `idle`**, ranked needs-you > idle > late > queued.
   `status.json` `schema` stays 1: a new value, not a renamed or removed key.
   Rendered with the late glyph (`⌛`, ASCII `~`), yellow. Task 25 edits the
   spec.
3. **Idle detection** is Linux only (CPU ticks from `/proc`); darwin and
   Windows raise no idle alert. `/proc/<pid>/stack` is unreadable without
   privilege (probed), so the alert names `wchan`, `/proc/locks` waits and
   holders (a dead holder is named with the processes that still hold the
   lock open), and lock paths from `fdinfo`. Threshold `[deadlines]
   idle_minutes = 10`; sampling every 30 s; `0` disables.
4. **Run-state schema:** an absent `schema` key reads as the literal 1 and
   then passes the mismatch check, so existing runs, the 13 stall fixtures and
   the goldens load unchanged, and a later bump never relabels old state.
5. **Statusline flag:** the spec's `--wrapped` (the brief said `--wrap`),
   plus `--settings <path>`, because the spec does not say how the wrapper
   finds its entry; the last matching entry wins, read from the user file
   only. Wrapped command timeout 2 s (the docs give none). Task 25 edits the
   spec.
6. **Templates reach agents through `spindle template <name>`** (embedded in
   the binary). `next` output and the goldens do not change.
7. **Plugin install** runs `claude plugin marketplace add` and
   `claude plugin install spindle@spindle` (CLI verified locally) instead of
   writing `extraKnownMarketplaces` (shape not confirmed in the docs). Every
   harness CLI string comes from `claudecode` helpers. Legacy plugins:
   `doctor` and `install` warn and print the one-line disable command;
   nothing is removed automatically.
8. **Stop hook output:** `spindle check` prints ready steps on stdout, but a
   Claude Code hook that exits 2 feeds stderr to the model, so
   `hooks/run-hook stop` moves the output to stderr; no engine change.
   Claude Code ends a turn after 8 consecutive stop blocks
   (`CLAUDE_CODE_STOP_HOOK_BLOCK_CAP`); accepted as the harness's own guard.
9. **PreToolUse on `AskUserQuestion`:** the docs say an *allow* for that tool
   must carry `updatedInput`; `check-ask` allows by exiting 0 with no output
   (no decision), which leaves the normal flow. Confirmed by acceptance
   step 4.
10. **`bin/spindle` shim** finds the real binary on `PATH` or in the usual
    install dirs and downloads nothing (signed releases are deferred);
    acceptance step 4 checks it resolves in a session.
11. **Settings and user config edits:** settings edits keep key order and
    unknown keys, with one backup at `<settings>.spindle-backup`. The user
    config is never rewritten: install appends a literal
    `[[statusline.wrapped]]` block, so comments and order survive. Uninstall
    and statusline restore are deferred.
12. **Skill and template text names no harness or model** (spec principle 8),
    stricter than the brief's allowance for the harness name. Core packages
    name no harness either: the statusline takes an injected session-dir
    function, and doctor takes adapter checks and fixes.
13. **Plan format:** this plan carries `spindle-task` blocks and Interfaces
    blocks for the fork flow. The plan parses; `spindle plan check`
    reports only size reasons: some tasks declare 4 files (cap 3) and
    several exceed 150 brief lines because of the inline test code. The fork
    flow executes them as written. The plan is longer than its spec sections
    (roadmap rule 8) because the caller asked for real test code.
14. **Opus tier** for Tasks 3, 4, 5, 9 and 23 (paths `internal/jobs`,
    `internal/graph`, `internal/engine`, user decision 4); Task 9 (signal
    code) also gets its own safety review. The fork flow sets the tier by
    hand.
15. **Statusline refresh (user decision):** `claudecode.DefaultRefreshSeconds`
    = 15 is the one constant. Install sets `statusLine.refreshInterval` to it
    only when the user has no value, prints a notice, and
    `spindle doctor --fix statusline-refresh` removes it again (only while
    it still equals the constant). A quiet session re-renders only on events
    or this timer, so the idle alert needs it; a wrapped user statusline
    also re-runs every 15 s.
16. **Native `status.json` readers:** no list ships (no known renderer
    exists today, and the user's statusline does not read the file). Spec
    §3.9's "left as is" rule applies once one exists.
17. **Collision with the "seams" PR:** this PR reads capabilities only
    through `Config.HarnessCaps(harness)`, which ignores `harness` today and
    returns `[capabilities] nested_search` (default true in `defaults.toml`;
    no harness names in Go code). The seams PR changes that body and the one
    `defaults.toml` line. Cost until it lands: a user who sets another
    harness gets the `## Search` text; no other harness is wired in this PR.
    Shared files to agree on before either lands: `internal/config/*`,
    `internal/graph/{graph,rules}.go`, and file names in
    `internal/harness/claudecode/`.
