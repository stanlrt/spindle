# Structured CLI/TUI Userflow Specification & Review Protocol

Define every user-facing CLI command or interactive TUI journey as a structured, testable Userflow before implementation, and verify every declared flow end-to-end (both interactive TTY and non-TTY/piped) during review.

This adapts Spindle's formal userflow contract to terminal interfaces where streams (`stdin`, `stdout`, `stderr`), TTY state, exit codes, and filesystem side effects replace browser DOM and network state.

## Required Userflow Fields

Every CLI/TUI userflow MUST specify:

- `id`: stable kebab-case identifier (for example, `init-repo-interactive`).
- `actor`: who or what invokes the command (for example, `developer in interactive TTY`, `CI script with non-TTY stdin`, `agent running --json`).
- `entry_point`: exact command invocation, flags, and environment variables (`TERM`, `NO_COLOR`, TTY/pipe mode).
- `preconditions`: filesystem state, config files, git status, or env vars required before step 1.
- `steps`: ordered list of interactions, each with:
  - `intent`: what the actor is trying to accomplish,
  - `action`: concrete command, keystroke (`Enter`, `Esc`, `Ctrl-C`, arrow keys), or piped input,
  - `system_response`: immediate observable `stdout` / `stderr` output, prompt rendering, and exit code,
  - `expected_state`: durable post-step filesystem state, restored terminal mode, and clean exit status.
- `error_and_recovery_branches`: concrete failure and abort paths — at minimum covering the four standard CLI/TUI branches below when applicable.
- `negative_control`: at least one concrete counterexample (a planted defect such as writing a file on cancel, hanging on non-TTY stdin, leaking prompts to `stdout`, or returning exit `0` on invalid flags) proving the test or walkthrough actually catches failure.

## Four Required CLI/TUI Modes & Recovery Branches

1. **Interactive TTY happy path:**
   - Prompts use plain, jargon-free English with clear Pros/Cons per option and a sensible default.
   - Before mutating files or user configuration, the tool shows a unified preview of all planned changes and asks for confirmation.
   - Confirming applies the changes atomically/cleanly, prints a concise confirmation, and exits `0`.
2. **Cancel-writes-nothing recovery (`Ctrl-C`, `Esc`, or `No`):**
   - Pressing `Ctrl-C` (SIGINT), `Esc`, or choosing `No` at any prompt aborts immediately.
   - Zero files are created, modified, or left partially written; terminal raw mode / cursor visibility is restored cleanly.
   - Exits with a clear non-zero status (`130` on SIGINT, or documented cancel code) and a short message on `stderr` confirming nothing was changed.
3. **Non-TTY / piped / automation mode (`--yes`, `--json`, redirected streams):**
   - When `stdin` is not a TTY, the tool MUST NEVER block waiting for interactive input.
   - With `--yes` (or explicit flags), it applies defaults deterministically; without required confirmation flags in non-TTY mode, it fails fast with an actionable `stderr` message naming the flag to pass.
   - With `--json` (or piped `stdout`), `stdout` emits strictly valid machine-readable output with zero ANSI escape sequences or prompt noise; diagnostics go to `stderr`.
4. **Invalid flag / malformed input recovery (exit `2`):**
   - Unknown flags, invalid enum values, or missing required arguments fail immediately with exit code `2` (usage error).
   - `stderr` explains what was invalid, shows the valid options or `--help` hint, and leaves all files untouched.

## Standard Templates

### TOML Format

```toml
[[userflows]]
id = "init-workspace-config"
actor = "developer in interactive TTY"
entry_point = "mycli init"
preconditions = [
  "Inside a clean git repository without existing config",
  "stdin, stdout, and stderr are attached to a TTY",
]

[[userflows.steps]]
intent = "Choose setup mode and review planned changes"
action = "Select the recommended option (with plain-English Pros/Cons) and press Enter"
system_response = "Unified preview lists every file to be created or edited and prompts [y/N]"
expected_state = "No files have been written yet"

[[userflows.steps]]
intent = "Confirm and apply configuration"
action = "Press y and Enter"
system_response = "Concise summary printed; process exits 0"
expected_state = "Declared config files exist with valid syntax; no extraneous files created"

[[userflows.error_and_recovery_branches]]
trigger = "Press Ctrl-C, Esc, or n at the preview prompt"
expected_behavior = "Terminal state restored cleanly; stderr confirms no files were modified; exits non-zero (130 on Ctrl-C)"
recovery = "Filesystem diff is empty; re-running `mycli init` starts cleanly from the same state"

[[userflows.error_and_recovery_branches]]
trigger = "Run `mycli init < /dev/null` in non-TTY mode without --yes"
expected_behavior = "Does not hang; stderr explains interactive confirmation requires a TTY or --yes; exits non-zero"
recovery = "Re-run `mycli init --yes --json`; stdout emits valid JSON and exits 0"

[[userflows.error_and_recovery_branches]]
trigger = "Run `mycli init --unknown-flag`"
expected_behavior = "stderr names `--unknown-flag` and points to `mycli init --help`; exits 2; writes nothing"
recovery = "Remove the invalid flag and re-run; exits 0"

[userflows.negative_control]
planted_failure = "Write the config file before asking for confirmation, or return exit 0 on unknown flag"
expected_detection = "Cancel-writes-nothing assertion fails on dirty workspace, or exit-2 check fails on status 0"
```

### Markdown Format

```markdown
### Userflow: `init-workspace-config`
- **Actor:** developer in interactive TTY
- **Entry point:** `mycli init`
- **Preconditions:** clean git repo without config; TTY attached
- **Steps:**
  1. **Intent:** Choose mode & review preview | **Action:** pick recommended option | **System response:** unified preview + confirmation prompt | **Expected state:** zero files written yet
  2. **Intent:** Confirm | **Action:** enter `y` | **System response:** concise summary, exit `0` | **Expected state:** config written cleanly
- **Error & recovery branches:**
  - *Cancel (`Ctrl-C` / `Esc` / `n`):* terminal restored, zero files written, non-zero exit (`130` on `Ctrl-C`).
  - *Non-TTY without `--yes`:* fails fast without hanging, names `--yes`; re-running with `--yes --json` outputs pure JSON on `stdout` and exits `0`.
  - *Invalid flag (`--unknown-flag`):* actionable `stderr` message, exit `2`, zero files written.
- **Negative control:** write files before confirmation or exit `0` on invalid flag; flow tests must fail.
```

## Paired Review-Time Verification Protocol

1. **Exercise interactive TTY paths** using a real PTY test or interactive terminal session: verify layout, keyboard navigation, unified preview before writes, and terminal restoration on exit/cancel.
2. **Verify cancel-writes-nothing:** snapshot the working directory (and any target user config dir) before running, trigger `Ctrl-C`, `Esc`, and `No`, and assert zero file creations or modifications.
3. **Exercise non-TTY / piped paths:** run with redirected `stdin`/`stdout` (e.g. `< /dev/null | cat`), `NO_COLOR=1`, and `TERM=dumb`; confirm zero hangs, zero ANSI escape codes in piped `stdout`, valid JSON under `--json`, and strict `stdout`/`stderr` separation.
4. **Verify exit codes and error messages:** test invalid flags and bad inputs for exit code `2` and actionable `stderr` guidance.
5. **Check metric validity (`negative_control`):** confirm the automated test or walkthrough actually fails when the planted failure is introduced rather than silently passing on a mocked stub.
