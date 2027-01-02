# Interactive `spindle init` Wizard & Single-Source Onboarding Questions

Turn `spindle init` from a silent template dumper into a polished, OS-agnostic interactive setup wizard powered by `charm.land/huh/v2`, driven by a single canonical question schema that is also exposed via `spindle init --questions [--json]` so agent skills (`setup-spindle`) and the interactive CLI never drift.

## Decisions

### 1. Dependency (`charm.land/huh/v2`)
- Add `charm.land/huh/v2` (latest `v2.0.x`, e.g. `v2.0.3`) to `go.mod` and `go.sum` via `go get charm.land/huh/v2`. Keep `CGO_ENABLED=0` cross-platform compatibility across Linux, macOS, and Windows.

### 2. Single Source of Truth (`internal/initcmd/questions.go`)
- Define `RepoContext`, `Question`, and `QuestionOption` in `internal/initcmd/questions.go`:
  - `Question` JSON fields: `id`, `flag`, `kind` (`"select"`, `"confirm"`, or `"input"`), `title`, `description`, `default`, `condition` (`omitempty`), `options` (`omitempty`).
  - `QuestionOption` JSON fields: `value`, `label`, `recommended` (`omitempty`), `summary`, `pros` (`[]string`), `cons` (`[]string`).
- `DetectContext(ctx context.Context, repoRoot string, env Env) RepoContext` inspects:
  - `Stack`: `DetectStack(repoRoot)` (preserve existing `DetectStack` signature and behavior; optionally also detect an `affected` gate if `package.json` defines `"check:affected"`).
  - `HasExistingConfig`: whether `.spindle.toml` already exists in `repoRoot`.
  - `IsGitHub` and `GitHubRepo`: parsed from `git remote get-url origin` (empty/false if no `origin` or non-GitHub remote; never error).
  - `Visibility`: `"public"`, `"private"`, or `""` — probed via `env.ProbeVisibility` (defaulting to `gh repo view --json isPrivate` only when `IsGitHub` and `gh` is on PATH; injectable in tests so unit tests never shell out to GitHub).
  - `Harnesses`: executables detected via `env.LookPath` (default `exec.LookPath`) among `claude`, `codex`, `agy`.
  - `BrowserTool`: first detected browser CLI via `env.LookPath` (e.g. `chrome-devtools-axi`).
- `BuildQuestions(rc RepoContext) []Question` builds the canonical onboarding questions in order. **Every select option MUST have plain, jargon-free English labels, summary, non-empty `pros`, and non-empty `cons`** so non-technical users can decide without knowing internal Spindle terms:
  1. `id: "reconfigure"` (`flag: "--reconfigure"`, `kind: "select"`, only included when `rc.HasExistingConfig` is true): `"false"` (Keep existing `.spindle.toml`, recommended) vs `"true"` (Replace `.spindle.toml` with new answers).
  2. `id: "mode"` (`flag: "--mode"`, `kind: "select"`):
     - `"solo"` (Recommended): Solo / on-demand — human opens their coding agent whenever they want to build something; the agent uses Spindle for that batch and exits cleanly with nothing left running in the background on a laptop.
     - `"team"`: Team / shared server — keep `spindle serve` running in the background on a shared server or dedicated terminal tab so teammates and multiple sessions can queue tasks continuously.
  3. `id: "merge"` (`flag: "--merge"`, `kind: "select"`):
     - `"by-type"` (Recommended): Auto-merge routine changes after checks & review pass; open a PR for sensitive areas (sign-in, payments, database migrations, CI/gates).
     - `"ask"`: Always open a Pull Request for human approval before merging.
     - `"auto"`: Auto-merge every change that passes checks and review.
  4. `id: "watch_ci"` (`flag: "--watch-ci"`, `kind: "select"`, included when `rc.IsGitHub` is true):
     - `"true"` (Recommended): Wait for GitHub checks to pass on PRs and main before finishing and cleaning up.
     - `"false"`: Finish right after local checks pass without waiting on GitHub Actions.
  5. `id: "visibility"` (`flag: "--visibility"`, `kind: "select"`):
     - Default `"public"` if `rc.Visibility == "public"`, else `"private"` (safe default that prevents false positives in private repos).
     - `"private"`: Private repo — scan task drafts for API keys, tokens, and passwords only (`[leak_lint] only = "secrets"`).
     - `"public"`: Public / open-source repo — full secret + privacy scan (blocks secrets, personal emails, phones, IPs, private paths).
     - `"off"`: Disable draft leak scanning (`[leak_lint] enabled = false`).
  6. `id: "full_gate"` (`flag: "--full-gate"`, `kind: "input"`):
     - Plain-English prompt for the verification check command Spindle runs before merging, defaulting to `rc.Stack.FullGate`.
  7. `id: "cross_vendor"` (`flag: "--cross-vendor"`, `kind: "select"`):
     - `"prefer"` (Recommended): Prefer a second AI tool to review changes (falls back automatically if only one tool is available).
     - `"off"`: Use a single AI tool for both building and reviewing.
  8. `id: "browser"` (`flag: "--browser"`, `kind: "select"`, included when `rc.BrowserTool != ""`):
     - `rc.BrowserTool` (Recommended): Enable live browser verification for visual/UI tasks.
     - `""`: Skip automatic browser checks.
  9. `id: "share_telemetry"` (`flag: "--share-telemetry"`, `kind: "select"`):
     - `"false"` (Recommended): Keep anonymous telemetry sharing off.
     - `"true"`: Opt in to sharing anonymous pass/fail counts to improve Spindle's model defaults (never includes code, file paths, repo names, or task IDs).

### 3. CLI Flags & Output (`spindle init`)
- Keep all existing flags working (`--dry-run`, `--no-user`, `--yes`, `--share-telemetry`).
- Add flags:
  - `--questions`: print onboarding questions (human-readable plain text by default, or JSON with `--json`) and exit `0` without modifying any files.
  - `--json`: with `--questions`, output JSON object `{"repo_root":"...","detected":{...},"questions":[...]}` to stdout.
  - `--reconfigure`: allow overwriting an existing `.spindle.toml` with the rendered config (without `--reconfigure`, non-interactive `spindle init` preserves an existing `.spindle.toml`).
  - `--mode solo|team`
  - `--merge by-type|ask|auto`
  - `--visibility private|public|off`
  - `--watch-ci` (bool, supports `--watch-ci` / `--watch-ci=true` / `--watch-ci=false`)
  - `--full-gate <cmd>`
  - `--cross-vendor prefer|require|off`
  - `--browser <cmd>`
- Track explicitly passed flags (`fs.Visit`) so defaults from `DetectContext` (like `watch_ci = true` on GitHub repos or `visibility = "public"` on detected public repos) apply when a flag is omitted, while explicit flags (including `--watch-ci=false` or `--full-gate ""`) always override auto-detection.
- Reject invalid enum values for `--mode`, `--merge`, `--visibility`, `--cross-vendor` with exit code `2` and a clear error on stderr.

### 4. Interactive `charm.land/huh/v2` Wizard (`internal/initcmd/wizard.go`)
- Runs ONLY when `env.TTY` is true (wired in `cmd/spindle/cmd_init.go` via `os.Stdin.Stat()` char-device check) AND `!opts.Yes` AND `!opts.DryRun` AND `!opts.Questions`.
- Non-TTY stdin, `--yes`, and `--dry-run` NEVER block waiting for input.
- Renders each `Question` from `BuildQuestions(rc)` directly via `charm.land/huh/v2` (`huh.NewForm`, `huh.NewSelect`, `huh.NewInput`, `huh.NewConfirm`), using `DescriptionFunc` on selects so the user sees the currently highlighted option's plain-English `Summary`, `Pros`, and `Cons` live as they move through choices.
- **Unified preview & single confirmation before writing:** After collecting answers (or before writing any file), show one clear summary of all planned repo changes (`.spindle.toml`, hooks, `.gitignore`) and user-level setup changes, and ask a single confirmation (`Apply these changes?`).
  - If the user declines or cancels (`huh.ErrUserAborted` / `No`), write ZERO files (neither repo files nor user-level files) and exit cleanly with a brief cancellation message.
  - If confirmed, write the repo files and invoke `UserSetup` with `yes=true` so the user is NOT prompted a second time by `spindle install`.
- Support `Env.In` and `Env.Accessible` (or injectable `Env.Wizard`) so unit tests can test the real `huh` wizard in accessible mode (stdin/stdout) as well as cancellation and flag overrides deterministically!

### 5. Rendered `.spindle.toml` & Tailored Next Steps
- Keep `RenderControlTOML(stack)` backwards-compatible (passes all existing tests, no hardcoded `max_tasks`, default `profile`, or model names).
- `RenderControlTOMLWithOptions(stack, opts)` emits valid TOML accepted by `dispatch.ParseControl`:
  - `merge = "<merge>"` (`by-type` default)
  - `shared = [...]`
  - `[gates]` (`full`, and `affected` if present)
  - `[review]` (`cross_vendor`, `shard_lines = 3000`)
  - `[land]` with `watch_pr_ci = true` and `watch_main_ci = true` when `WatchCI` is true
  - `[leak_lint]` with `only = "secrets"` when `Visibility == "private"`, `enabled = false` when `Visibility == "off"` (omitted when `"public"` or unset, since default is enabled full scan)
  - `[capabilities]` with `browser = "<cmd>"` when non-empty
  - `[schedule]` with `fair_share = true` and `aging_window = "30m"` when `Mode == "team"`
  - `[telemetry]` with `share = true/false`
  - Default harness profiles (`claude`, `codex`, `agy`) without hardcoded model names.
- **Tailored Next steps:**
  - When `Mode == "solo"` (default): tell the user to commit the repo config files and open their coding agent whenever they want to build a feature — explicitly noting that the agent runs Spindle for that batch and exits cleanly, with nothing left running in the background. Do NOT tell solo users to keep `spindle serve` running!
  - When `Mode == "team"`: tell the user to commit the repo config files and start `spindle serve` on a shared server or dedicated terminal tab so teammates and multiple sessions can queue tasks continuously.
