# Built-In `plugins/tui-ux` & `plugins/agent-skills` Plugins + Release Bundling

Create two new built-in Spindle plugins — `plugins/tui-ux/` (CLI & TUI UX contracts, adapting `plugins/ux`'s formal userflows) and `plugins/agent-skills/` (agent-skill authoring & review contracts) — and bundle both into `spindle-plugins.tar.gz` in `.github/workflows/release.yml` (so downstream repositories receive them automatically on release bump) and dogfood them in `.spindle.toml`.

## Decisions

### 1. Research First
- Read `plugins/ux/plugin.toml`, `plugins/ux/skills/userflow-spec.md`, `plugins/ux/skills/ux-review.md`, `plugins/ux/bin/enrich`, and `plugins/ci-design/plugin.toml` first to match Spindle's exact plugin manifest & JSON enrich protocol.
- Research established public guidelines on the web before authoring the skills:
  - For `plugins/tui-ux`: `clig.dev` Command Line Interface Guidelines, NO_COLOR/TERM/TTY conventions, interactive TUI accessibility & progressive disclosure patterns.
  - For `plugins/agent-skills`: Anthropic/community agent-skill authoring best practices (concise trigger-focused descriptions, progressive disclosure, tight word/token budgets, single-source code generation, negative-control evals/tests, plain jargon-free user-facing Pros/Cons).

### 2. `plugins/tui-ux/`
- `plugin.toml`:
  - `name = "tui-ux"`, `version = "0.1.0"`, `api_version = 1`
  - `matches = ["cmd/**", "**/cli/**", "**/tui/**", "**/initcmd/**", "apps/cli/**"]`
  - No `requires = ["browser"]`.
  - `[commands]`: `enrich = "bin/enrich"` (executable `0755`, valid JSON output matching Spindle's plugin enrich protocol).
- `skills/tui-userflow.md` (`when = ["brainstorming", "planning", "reviewing"]`):
  - Adapts `plugins/ux/skills/userflow-spec.md`'s formal structured userflow + recovery branches + planted negative controls to CLI/TUI workflows (interactive TTY happy path, Ctrl-C/Esc/No cancel-writes-nothing recovery, non-TTY/`--yes`/`--json` piped mode, invalid flag/input exit-2 recovery).
- `skills/cli-tui-ux.md` (`when = ["brainstorming", "building", "reviewing"]`):
  - Plain, jargon-free English prompts with clear Pros/Cons per option, standard CLI ergonomics (`clig.dev`), stdout vs stderr separation, `NO_COLOR`/`TERM=dumb`/accessible fallback, actionable error messages, unified preview before mutating files.

### 3. `plugins/agent-skills/`
- `plugin.toml`:
  - `name = "agent-skills"`, `version = "0.1.0"`, `api_version = 1`
  - `matches = ["skills/**", "**/SKILL.md", ".agents/skills/**", ".claude/skills/**"]`
  - No external capability requirements.
  - `[commands]`: `enrich = "bin/enrich"` (executable `0755`, valid JSON output).
- `skills/skill-authoring.md` (`when = ["brainstorming", "building"]`):
  - Single source of truth (generate command/flag/option docs from code rather than hand-duplicating Markdown), trigger-only front-matter descriptions (`Use when ...`), tight word budgets, progressive disclosure, jargon-free user choices with Pros/Cons, and Spindle plugin containment (all `[[skills]]` and `[commands]` paths must stay inside the plugin directory — no `..` or escaping symlinks).
- `skills/skill-review.md` (`when = ["reviewing"]`):
  - Check code-to-skill parity, word/token budget compliance, negative-control tests/evals, and plain-English Pros/Cons on user-facing decisions.

### 4. Release Bundling, Dogfooding & Tests
- Update `.github/workflows/release.yml` so `spindle-plugins.tar.gz` bundles `ci-design frontend ux tui-ux agent-skills`.
- Update `.spindle.toml` `[plugins]` `dirs = ["plugins/ci-design", "plugins/tui-ux", "plugins/agent-skills"]` (keep `frontend` and `ux` excluded in Spindle's own `.spindle.toml` so `spindle status` has 0 browser-capability warnings).
- Add tests in `plugins/tui-ux/plugin_test.go` and `plugins/agent-skills/plugin_test.go` verifying `plugin.Discover`, glob matching (including `cmd/spindle/cmd_init.go`, `apps/cli/src/index.ts`, `skills/setup-spindle/SKILL.md`), and `bin/enrich` execution.
- Keep all plugin files 100% free of private repo names or personal paths.
