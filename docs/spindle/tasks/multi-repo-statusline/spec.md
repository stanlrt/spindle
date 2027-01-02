# Global Multi-Repo Statusline & Machine-Level Scope Setting

Allow users who run Spindle across multiple repositories on one machine to configure `[statusline] scope = "global"` in their machine config (`$XDG_CONFIG_HOME/spindle/config.toml`, falling back to `~/.config/spindle/config.toml`) so `spindle statusline` displays **1 active repository per line** with its ellipsized repository name instead of `"spindle"`, while keeping `"repo"` (current behavior) as the default.

## Decisions

### 1. Machine Config (`internal/statusline/userconfig.go`)
- Extend `layerStatusline` with `Scope string` (`toml:"scope"`):
  - Valid values: `""` or `"repo"` (default — current repo only) and `"global"` (all active Spindle repos on this machine, 1 repo per line).
  - Add `StatuslineScope() (string, error)` returning `"repo"` when unset/missing, `"global"` when configured, or an error on unknown values.
  - Add `SetStatuslineScope(scope string) error` that updates/creates `[statusline]` `scope = "<scope>"` in `UserFile()` atomically while preserving existing `embedded` and `[[statusline.wrapped]]` entries (and any other sections).

### 2. Lightweight Machine-Wide Active-Repo Registry (`internal/statusline/registry.go`)
- Store a small JSON registry at `$XDG_CACHE_HOME/spindle/active-repos.json` (falling back to `~/.cache/spindle/active-repos.json`; overridable via `SPINDLE_ACTIVE_REPOS_FILE` for tests).
- Entry fields: `repo_root` (absolute path), `name` (basename of `repo_root`), `updated_at` (RFC3339 timestamp).
- Provide `RegisterRepo(repoRoot string)` (atomic write, deduplicated by cleaned absolute path, prunes missing directories or entries whose `.spindle.toml` no longer exists) and `ListRegisteredRepos() ([]RegisteredRepo, error)` (fail-open, returns nil on missing/corrupt file so `spindle statusline` never blocks or errors).
- Call `statusline.RegisterRepo(mainRoot)` from `spindle serve`, `spindle task add`, and local `spindle statusline` when inside a Spindle repo so active repos are automatically tracked with zero disk scanning.

### 3. Rendering (`internal/taskcli/statusline.go` & `internal/statusline/statusline.go`)
- Add `--single-line` flag to `spindle statusline` (used by single-row harnesses such as the Codex MCP statusline provider in `internal/harness/codex/statusline.go`).
- When `scope == "repo"` (default): preserve existing single-repo behavior unchanged (`spindle ...`, empty outside Spindle repos).
- When `scope == "global"`:
  - Collect the current repo (if inside a Spindle repo) plus all registered active repos from `statusline.ListRegisteredRepos()` (deduplicated by canonical path; skipping repos that no longer exist or have 0 open tasks unless it is the current idle Spindle repo).
  - Put the current repo first (if active/present), then remaining active repos sorted by name (blocked repos first, then running/queued).
  - For each repo line, replace the literal `"spindle"` label with the **ellipsized repo name** (e.g., max 14 display columns, truncating with `…` or `...` in ASCII mode) so the user immediately sees which repo each bar belongs to (e.g. `⠋ my-app ████░ 80% | ...`).
  - **Active task display & bounded vs continuous serve mode (applies in both `"repo"` and `"global"` scopes):**
    - Record whether the active `spindle serve` process is continuous (`spindle serve` without `--until-done`) vs bounded (`--until-done`) in the local serve state/lock metadata so `spindle statusline` can read it with zero extra git calls.
    - **Bounded batch (`--until-done` or no continuous daemon):** keep the progress bar + `%`.
    - **Continuous runner (`spindle serve` without `--until-done`):** omit the progress bar and `%` completely (since a continuously refilling DAG has no fixed denominator) and show the active tasks plus `+N queued` when queued tasks exist (e.g., `◐ repo · ■ task-a · ● task-b · +5 queued`; compact: `◐ repo · ●●■ · +5`).
    - Drop the misleading `→ ` prefix and redundant `(building)` / `(checking)` / `(reviewing)` phase words when rendering named active tasks.
    - When terminal width allows, put each active task's **colored status glyph directly to the left of its task name** (e.g., `■ interactive-init-wizard · ● jargon-free-skills · ● readme-statusline-legend`), listing as many active tasks as fit in the available width (falling back to `+N` for any remaining active tasks that don't fit).
    - In compact/narrow layouts (when task names don't fit), drop task names completely and render only the compact colored glyph cluster (e.g., `●●■`).
  - In multi-line mode (default for Claude Code / `agy`): emit **one line per repo** (plus any blocked alert line), capped sensibly (e.g. up to 5 repos; if more, append a compact `+N more repos` suffix on the last line).
  - In `--single-line` mode (Codex MCP provider): join active repos on one compact line separated by ` · ` (ellipsized to width).
  - If NO repo is active and cwd is not a Spindle repo, print nothing (`""`).

### 4. Onboarding Integration (`internal/initcmd/`)
- Add a machine-level question `id: "statusline_scope"` (`flag: "--statusline-scope"`, `kind: "select"`, values `"repo"` Recommended vs `"global"`) to `BuildQuestions(rc)` in `internal/initcmd/questions.go` with plain, jargon-free English labels, summary, `pros`, and `cons`:
  - `"repo"` (Recommended): "Current project only" — Pros: clean and focused; non-Spindle folders stay quiet. Cons: you won't see tasks running or waiting in other projects until you switch to them.
  - `"global"`: "All active projects on this machine (1 line per project)" — Pros: see progress and blockers across every project you have running, no matter which terminal you're in. Cons: uses extra status-bar lines when multiple projects are active at once.
- When `--statusline-scope` is chosen (in interactive wizard or via `--yes --statusline-scope=global` when `--no-user` is not set), persist it to `~/.config/spindle/config.toml` via `statusline.SetStatuslineScope(...)` (and include it in the unified dry-run/confirmation preview).
- Never write machine-level `statusline_scope` into `.spindle.toml` — it belongs strictly in the machine config (`~/.config/spindle/config.toml`).
