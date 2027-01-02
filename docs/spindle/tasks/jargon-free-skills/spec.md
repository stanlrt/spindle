# Single-Source Onboarding & Jargon-Free Pros/Cons in Agent Skills

Keep agent-driven setup (`setup-spindle`) strictly aligned with the CLI (`spindle init`) with zero drift, make user-facing questions across skills plain and jargon-free with clear pros and cons, and clarify the solo on-demand workflow so laptop users are not pushed toward an always-on background daemon.

## Decisions

### 1. `skills/setup-spindle/SKILL.md`
- Replace static hardcoded onboarding steps with a single-source workflow backed by the binary:
  1. Run `spindle init --questions --json` to read the repo-aware onboarding questions, recommended defaults, and plain-English pros and cons directly from the binary (never invent or duplicate a separate question list).
  2. Present any unsettled onboarding choices to the user in plain, jargon-free language with each option's **pros and cons** so non-technical users can pick easily (especially Solo / on-demand where the coding agent runs Spindle for the batch and exits with nothing left running on a laptop, versus Team / shared server running `spindle serve` continuously).
  3. Apply the user's choices via `spindle init --yes` with the matching flags returned in the JSON (or let the user run `spindle init` interactively in their terminal, or `--no-user` for repo-only changes, or `--dry-run` to preview).
  4. Verify with `spindle doctor` (and `spindle session check` if hooks were just installed in an active session).
  5. Tailor `.spindle.toml` (`[gates]` with `edited`, `affected`, `full`; `[capabilities]` including `browser`; `[plugins]`; `[types.*]` including `login`, `payments`, `migrations`, `gates`; and never hardcoding `max_tasks`, default `profile`, or model names).
- Must stay <= 500 words and contain zero `testutil.BannedNames` matches.

### 2. `skills/brainstorming/SKILL.md`
- Strengthen step 3 / step 4 so that whenever presenting questions or approaches to the human, the agent uses **plain, jargon-free language** and gives **clear pros and cons** for each option (avoiding unexplained internal terms so non-technical users can pick confidently).
- Preserve all required markers checked by `TestBrainstormingRules` (`[plugins]`, `builder-check`, `## Decisions`, `writing-tasks`), stay <= 500 words, and contain zero `testutil.BannedNames` matches.

### 3. `skills/using-spindle/SKILL.md`
- Clarify the solo on-demand default: for normal work, run `spindle serve --until-done` so the batch finishes and exits cleanly (nothing stays running in the background on a laptop), using always-on `spindle serve` only when running a continuous shared queue.
- Preserve all skill links (`brainstorming`, `writing-tasks`, `metrics`, `setup-spindle`), stay strictly <= 250 words (`limits["using-spindle"] = 250`), and contain zero `testutil.BannedNames` matches.

### 4. `skills/skills_test.go`
- Add assertions verifying:
  - `setup-spindle/SKILL.md` references `spindle init --questions --json`, plain-language `pros` and `cons`, and solo/on-demand vs shared runner guidance.
  - `brainstorming/SKILL.md` mentions `pros` and `cons` and jargon-free/plain language for user choices.
  - `using-spindle/SKILL.md` mentions `spindle serve --until-done`.
- All existing tests in `./skills/...` must continue to pass.
