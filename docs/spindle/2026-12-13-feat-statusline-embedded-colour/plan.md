# Embedded statusline and a coloured progress line

**Spec:** `docs/spindle/2026-12-13-feat-statusline-embedded-colour/spec.md` R1 to R5.
**Goal:** Let a user statusline embed the spindle segment without doctor warnings or install wrapping, and give the progress line a spinner, a bar, agent and job glyphs and colours.

```spindle-run
type = "feat"
slug = "statusline-embedded-colour"
```

| Symbol | Producer |
|---|---|
| `config.StatuslineEmbedded` | 1.1 |

## Task 1: Embedded statusline

```spindle-task
id = "1"
integration_test = "go test -p 1 ./internal/config/ ./internal/harness/claudecode/ ./internal/install/ ./cmd/spindle/"
```

### Task 1.1: The statusline.embedded user key

Decisions: add `Embedded bool` with tag `toml:"embedded"` to `layerStatusline`
in `internal/config/load.go`, next to `Wrapped`. Add
`func StatuslineEmbedded() (bool, error)` in the same file: it reads only the
user file (`UserFile()`), as `UserStatusline` does, returns `false, nil` when
the file is missing, and returns the decode error otherwise. Share the read
and decode with `UserStatusline` through one private helper; do not change
`UserStatusline`'s behaviour. A repo or workspace layer that sets
`[statusline] embedded` already fails with "statusline: user config only"
through `apply`; keep that and pin it. `Load` must accept the key in the user
file (no "unknown key" error).
Review Focus: missing user file; `embedded = true`; key absent; repo layer
sets it; user file with both `embedded` and `[[statusline.wrapped]]`.

```spindle-task
id = "1.1"
files = ["internal/config/load.go", "internal/config/config_test.go"]
produces = ["config.StatuslineEmbedded"]
consumes = []
test = "go test -p 1 ./internal/config/"
risk = ["parsing-semantics"]
```

### Task 1.2: Doctor accepts an embedded statusline

Decisions: `claudecode.DoctorChecks` gains a last parameter
`embedded func() bool` (nil means false). In the check, where
`user.SpindleStatusline(self)` is not ok: if `embedded != nil && embedded()`
and the user statusline is a non-empty command (`typ, cmd, has :=
user.StatusLine()`; `has && (typ == "command" || typ == "") && cmd != ""`, as
`install.go` decides), append the OK finding (`Warn: false`) with the exact
text "statusline shows spindle (embedded in your own statusline command)" and
skip the binary and wrapped checks. Restructure so both OK paths fall through
to the single existing refresh-interval check (`doctor.go:85-88`); no second
copy. Otherwise warn as today. Update every existing `DoctorChecks` call in
`doctor_test.go` to pass `nil`. In `cmd/spindle/cmd_doctor.go`, pass a
function that returns `config.StatuslineEmbedded()`'s value and false on
error.
Review Focus: embedded with a non-spindle command; embedded nil or false;
embedded with no statusline or a non-command type warns as today; embedded
with refresh interval 15 shows the refresh finding; embedded while the
command is spindle's own (normal OK path, no embedded text).

```spindle-task
id = "1.2"
files = ["internal/harness/claudecode/doctor.go", "internal/harness/claudecode/doctor_test.go", "cmd/spindle/cmd_doctor.go"]
produces = []
consumes = ["config.StatuslineEmbedded"]
test = "go test -p 1 ./internal/harness/claudecode/ ./cmd/spindle/"
risk = []
```

### Task 1.3: Install leaves an embedded statusline alone

Decisions: `install.Env` gains `StatuslineEmbedded bool`. In `Run`, in the
statusline switch, add a case before `default` (after the
`s.ShowsSpindle(e.Exe)` case): `e.StatuslineEmbedded` with a non-empty
command statusline. It changes nothing in `statusLine.command`, sets no
`wrapOld`, and appends the note
"statusline embeds spindle (statusline.embedded); left as is". The
refresh-interval change after the switch still applies. `InstallCommand`
fills `StatuslineEmbedded` from `config.StatuslineEmbedded()`; on error it
prints `spindle install: <err>` to stderr and returns 1.
Review Focus: embedded with a foreign command (no wrap, no user-file write,
note printed); embedded with no statusline (sets `spindle statusline` as
today); embedded with spindle's own command (repoint as today); embedded
with a non-command type; not embedded (wraps as today).

```spindle-task
id = "1.3"
files = ["internal/install/install.go", "internal/install/install_test.go"]
produces = []
consumes = ["config.StatuslineEmbedded"]
test = "go test -p 1 ./internal/install/"
risk = []
```

## Task 2: New statusline look

```spindle-task
id = "2"
integration_test = "go test -p 1 ./internal/status/ ./internal/statusline/"
```

### Task 2.1: Spinner, bar, agent and job glyphs, colours

Decisions, all in `internal/status/render.go` (`RenderLine`, `normalLine`,
`alertLine`, `glyphSet`):
- Layout, colour off: wide (>= 120)
  `◐ spindle ▰▰▰▰▰▰▰▰▱▱ 82% · ◆ batch 3/5 · ●●■ · → implement task 2.1 · $0.41`;
  medium (80-119) `◐ ▰▰▰▰▱ 82% · ◆ b3/5 · ●●■ · → implement 2.1`; narrow (< 80)
  `◐ 82% ●2 ■1`. The `next` part is `→ ` plus `friendly(step, wide)` (no
  `next: ` word).
- Spinner: `LineEnv` gains `Frame int`. `LineEnvFor` sets it to
  `int(clock().Unix() % 4)`. Frames `◐ ◓ ◑ ◒` (ASCII `| / - \`), index
  `Frame mod 4`.
- Bar: 10 cells wide, 5 medium, none narrow. Filled = round(percent / 10)
  wide, round(percent / 20) medium, clamped to the cell count. `▰` filled,
  `▱` empty (ASCII `#`, `-`).
- Agents and jobs: `Snapshot` (`internal/status/status.go`) gains
  `Jobs []string` (json `jobs,omitempty`): the live command step ids that
  `runningOf` adds from `live`. `Running` keeps its meaning (agents plus
  jobs), so `RenderBrief` and the JSON readers are unchanged. Agents are
  `Running` minus `Jobs`. For each kind with 1 to 5 steps, outside narrow,
  the glyph repeats once per step: agents `●`, then jobs `■` (`●●■`). With
  more than 5 of a kind, and always in narrow, that kind is glyph plus count
  (`●7`, `■2`). Repeated kinds join with no space (`●●■`); when either kind is a count, the kinds join with one space at every tier (`●7 ■2`, `●● ■7`, narrow `●2 ■1`). A kind with
  none is left out. Nothing running: `○`. No word in any tier. ASCII: agent
  `*`, job `%`, none `o`.
- Glyphs: done `✓` (ASCII `+`), abandoned `✕` (`x`), needs-you `◉` (`!`),
  idle and late `⧗` (`~`), queued `⏵⏵` (`=`). Batch prefix `◆ ` (ASCII `# `),
  next prefix `→ ` (ASCII `> `). No glyph may have an emoji presentation.
- Colours when `env.Color`: spinner cyan `\x1b[36m`; filled cells and the
  percent grey `\x1b[90m` below 25, cyan from 25 to 89, green `\x1b[32m`
  from 90; empty cells grey; batch blue `\x1b[34m`; agents green; jobs yellow `\x1b[33m`;
  nothing-running `○` grey; next dim `\x1b[2m`; cost magenta `\x1b[35m`; separators grey. Each
  coloured part is `code + text + "\x1b[0m"`. Done line bold green `\x1b[1;32m`, abandoned
  grey, alerts as today (needs-you red, others yellow).
- Drop order as width shrinks: cost, next, batch, bar. Fit on the plain parts
  (`termwidth.Width` without codes), then colour the kept parts. `capRunes`
  applies to plain text only. An empty line stays "" (no codes). With
  `env.Color` false there are no escape codes.
- Tests: update every expectation that pins the old glyphs or layout in
  `internal/status/status_test.go`, `internal/status/w1_test.go`,
  `internal/status/render_idle_test.go` and
  `internal/statusline/statusline_test.go` (`TestPlainUsesSessionDir` runs with
  colour on, `TestWrappedAppendsSegmentLastEntryWins` with `NO_COLOR`. Package
  statusline cannot set `status.clock`, so each test accepts any of the four
  spinner frames: build the four expected strings and check that the output
  is one of them. In `TestLineEnvFor`, fix `clock`, as
  `TestStatusCommandWalksUp` does, and add the expected `Frame` to each
  `want`.) Regenerate the line goldens with
  `go test -p 1 ./internal/status/ -run TestRenderLineGoldens -update` and
  check the diff. Rename
  `TestRenderLineColourOnAlertsOnly` to `TestRenderLineColour` and cover the
  colours above. Update the comment at `render.go:76` ("used on alert lines
  only").
Review Focus: agents 0, 5 and 6 with jobs 0 and 1 at each tier; narrow always counted; bar
colour at 24, 25, 89 and 90 percent; drop order keeps percent and running at
a tight width with colour on; ASCII fallback with colour off.

```spindle-task
id = "2.1"
files = ["internal/status/status.go", "internal/status/render.go", "internal/status/status_test.go", "internal/status/w1_test.go", "internal/status/render_idle_test.go", "internal/statusline/statusline_test.go", "internal/status/testdata/golden/line-ascii-wide.txt", "internal/status/testdata/golden/line-color-late.txt", "internal/status/testdata/golden/line-color-needs-you.txt", "internal/status/testdata/golden/line-medium-late.txt", "internal/status/testdata/golden/line-medium-needs-you.txt", "internal/status/testdata/golden/line-medium.txt", "internal/status/testdata/golden/line-narrow-needs-you.txt", "internal/status/testdata/golden/line-narrow-queued.txt", "internal/status/testdata/golden/line-narrow.txt", "internal/status/testdata/golden/line-unknown-width.txt", "internal/status/testdata/golden/line-wide-needs-you.txt", "internal/status/testdata/golden/line-wide.txt"]
produces = []
consumes = []
test = "go test -p 1 ./internal/status/ ./internal/statusline/"
risk = ["parsing-semantics"]
```

## Task 3: Docs

```spindle-task
id = "3"
integration_test = "go test -p 1 ./internal/status/"
```

### Task 3.1: Describe embedding and the new colours

Decisions: in `docs/specs/2026-12-13-spindle-design.md`, replace the bullet
"Colour only on alerts (yellow idle/late/queued, red needs-you)." with:
the colours of spec R4 (spinner cyan; bar and percent grey below 25 %, cyan
to 89 %, green from 90 %; batch blue; agents green; jobs yellow; next dim; cost magenta;
done green; abandoned grey; needs-you red; idle, late and queued yellow);
keep the `--color` and `NO_COLOR` sentences. Replace the layout bullets
(wide, medium, narrow, alerts, drop order, ASCII fallback) with spec R4's
layout (use Task 2.1's layout strings: `→ implement task 2.1` wide, `→ implement 2.1` medium), glyphs, agent and job form, drop order (cost, next, batch, bar)
and ASCII fallback. In the status-file bullet, replace `` `batch`, `running`, `next` and `cost_usd`. `` with `` `batch`, `running` (agent and job steps), `jobs` (the live command steps among `running`; left out when there are none), `next` and `cost_usd`. ``
After the paragraph on wrapping the statusline, add: a user statusline that
runs `spindle statusline` itself declares `[statusline] embedded = true` in
the user config; then install leaves the command alone and doctor accepts
it. In `README.md`, add a short "Your own statusline" note: run
`spindle statusline` with the harness stdin JSON on stdin and the window
width in `COLUMNS`; empty output means no line; set
`[statusline] embedded = true` in `~/.config/spindle/config.toml`. In the
design spec's config sample, add `# [statusline]` and
`# embedded = false  # your statusline runs spindle statusline itself; user file only`
before the `[[statusline.wrapped]]` lines. In the sentence that lists the
user-file-only keys, replace `[[statusline.wrapped]]` with
`[statusline] embedded and [[statusline.wrapped]]`.
Review Focus: the design spec and README name the same key; the colour list
matches render.go.

```spindle-task
id = "3.1"
files = ["docs/specs/2026-12-13-spindle-design.md", "README.md", "docs/spindle/2026-12-13-feat-statusline-embedded-colour/spec.md"]
produces = []
consumes = []
test = "go test -p 1 ./internal/status/"
risk = []
```
