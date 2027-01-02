# CLI & TUI UX Design Contract

Build command-line tools and terminal UIs that are humane for people, composable for scripts, and accessible across every terminal environment. Grounded in [clig.dev](https://clig.dev/), `NO_COLOR`, and POSIX stream conventions.

## 1. Plain, Jargon-Free Prompts with Pros & Cons

Whenever a CLI or TUI asks the user to make a decision (setup wizards, mode pickers, conflict resolution, confirmation dialogs):

- **Plain English first:** describe what each choice actually does to the user's files, workflow, or speed — avoid unexplained internal jargon, implementation class names, or opaque acronyms.
- **Explicit Pros and Cons per option:** give every meaningful choice 1–2 concise Pros and Cons so a first-time user can decide without reading source code or external docs.
- **Clear recommended default:** mark one safe default as `(Recommended)` and select it when the user presses `Enter` (or passes `--yes`).
- **Progressive disclosure:** keep the primary prompt focused on the 2–4 decisions that matter; move advanced or infrequent knobs to flags or an optional "Customize" step.

## 2. Unified Preview Before Mutating Files (Cancel Writes Nothing)

- **Preview before writing:** any command that creates, edits, or deletes multiple files (or touches user-level config outside the repo) MUST show one unified summary or diff of all planned changes before applying them, and support `--dry-run`.
- **Cancel writes nothing:** aborting via `Ctrl-C` (SIGINT), `Esc`, or choosing `No` MUST leave the repository and home directory completely untouched. Never mutate files before the final confirmation.
- **Clean terminal teardown:** interactive TUIs (raw mode, alternate screen, hidden cursor) MUST restore terminal state on normal exit, error, and signal (`SIGINT`/`SIGTERM`) so the user's shell is never left corrupted.

## 3. Strict `stdout` vs `stderr` Separation

- **`stdout` is for data:** emit only primary command output (results, tables, `--json` payloads, generated content) to `stdout` so users can pipe `cmd | jq` or `cmd > out.txt` reliably.
- **`stderr` is for humans and diagnostics:** send errors, warnings, interactive prompts, spinners, and progress indicators to `stderr`.
- **Keep `stderr` clean:** do not treat `stderr` as a verbose debug dump during normal runs. Gate diagnostic traces behind `--verbose` or a debug env var so real warnings and prompts stay scannable.

## 4. TTY Detection, `NO_COLOR`, and Accessible Fallback

Check `stdin`, `stdout`, and `stderr` TTY status **independently** — `stdout` may be piped to a file while `stderr` is still attached to a human's terminal.

### Color Precedence Hierarchy

1. **Explicit CLI flag:** `--no-color` / `--color=never` or `--color=always` always wins.
2. **`NO_COLOR` environment variable:** when set and non-empty (any value, e.g. `NO_COLOR=1`), disable all ANSI color escape sequences by default.
3. **`FORCE_COLOR`:** when explicitly set (and neither `--no-color` nor `NO_COLOR` disables it), allow color.
4. **Terminal capability:** when `TERM=dumb` or `TERM` is unset, disable colors, cursor movement, spinners, and box-drawing animations.
5. **Stream TTY check:** emit color/rich formatting on a stream only when that stream is a TTY.

### Non-TTY & Accessibility Rules

- **Never hang on non-TTY `stdin`:** if confirmation or input is required and `stdin` is not a TTY, fail immediately with a clear `stderr` message telling the user which flag (`--yes`, `--non-interactive`, or explicit option flag) to pass.
- **Accessible fallback:** interactive TUIs must remain readable and operable when `NO_COLOR=1`, `TERM=dumb`, or a screen reader is active (avoid conveying meaning by color alone; pair status icons/colors with explicit text labels like `OK`, `WARN`, `ERROR`).
- **Keyboard clarity:** display a concise key legend (`↑/↓ move • Enter select • Esc cancel`) and avoid conflicting or undocumented keybindings.

## 5. Semantic Exit Codes & Actionable Error Messages

Use consistent exit codes so scripts and CI pipelines can branch reliably:

- **`0`**: success.
- **`1`**: runtime or operational failure (I/O error, failed check, network failure).
- **`2`**: invalid CLI usage, unknown flag, or malformed argument/input.
- **`130`**: interrupted by user (`Ctrl-C` / `SIGINT`).

Every error message on `stderr` MUST be actionable:
1. State **what failed** in plain language (include the exact flag, path, or command).
2. State **why** (the concrete cause, not a raw stack trace).
3. State **how to recover** (the exact command, flag, or `--help` invocation to fix it).
