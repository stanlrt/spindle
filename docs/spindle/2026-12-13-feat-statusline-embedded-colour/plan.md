# Embedded statusline and a coloured progress line

**Spec:** `docs/spindle/2026-12-13-feat-statusline-embedded-colour/spec.md` R1 to R5.
**Goal:** Let a user statusline embed the spindle segment without doctor warnings or install wrapping, and colour the normal progress line.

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

## Task 2: Coloured progress line

```spindle-task
id = "2"
integration_test = "go test -p 1 ./internal/status/ ./internal/statusline/"
```

### Task 2.1: Colour the normal, done and abandoned lines

Decisions: in `internal/status/render.go`, add `ansiCyan = "\x1b[36m"`,
`ansiGreen = "\x1b[32m"`, `ansiGrey = "\x1b[90m"` next to the existing
constants. In `RenderLine`, when `env.Color` is true: wrap the done line in
green, the abandoned line in grey and the normal line in cyan, each as
`color + line + ansiReset`. Colour wraps the already fitted line, so
`capRunes` and the drop order are unchanged. Alerts keep their current
colours. An empty line stays empty (no escape codes). With `env.Color` false
the output is byte-identical to today. Rename
`TestRenderLineColourOnAlertsOnly` in `internal/status/status_test.go` to
`TestRenderLineColour`: the normal line expects the `\x1b[36m` prefix and
`\x1b[0m` suffix, the done line `\x1b[32m`; add the abandoned
(`\x1b[90m`), colour-off and narrow-width cases there. In
`internal/statusline/statusline_test.go`, `TestPlainUsesSessionDir` expects
`"\x1b[36m⟳ 40% ▶1\x1b[0m\n"`: statusline wiring calls
`LineEnvFor(lookup, true)`, so colour is on without `NO_COLOR`. Update the
comment at `render.go:76` ("used on alert lines only") to name every
coloured line.
Review Focus: normal line with colour on and off; done and abandoned lines;
an alert keeps yellow or red; inactive run without the finished phase stays
""; narrow tier with colour fits the same visible width.

```spindle-task
id = "2.1"
files = ["internal/status/render.go", "internal/status/status_test.go", "internal/statusline/statusline_test.go"]
produces = []
consumes = []
test = "go test -p 1 ./internal/status/ ./internal/statusline/"
risk = []
```

## Task 3: Docs

```spindle-task
id = "3"
integration_test = "go test -p 1 ./internal/status/"
```

### Task 3.1: Describe embedding and the new colours

Decisions: in `docs/specs/2026-12-13-spindle-design.md`, replace the bullet
"Colour only on alerts (yellow idle/late/queued, red needs-you)." with:
normal line cyan, done green, abandoned grey, alerts yellow (idle, late,
queued) and red (needs-you); keep the `--color` and `NO_COLOR` sentences.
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
files = ["docs/specs/2026-12-13-spindle-design.md", "README.md"]
produces = []
consumes = []
test = "go test -p 1 ./internal/status/"
risk = []
```
