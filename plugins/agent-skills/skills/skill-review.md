# Agent-Skill Review Contract

Review every new or modified `SKILL.md` (and its bundled `references/`, `templates/`, or `scripts/`) as executable prompt software — checking parity, token efficiency, trigger accuracy, and user clarity.

## 1. Code-to-Skill Parity

- **Commands, flags, and paths exist:** verify every command, subcommand, flag, environment variable, and file path mentioned in the skill exists in the repository with the exact spelling and semantics described.
- **Single source of truth:** flag hand-duplicated flag/option tables that should be generated from code or replaced by `<tool> --help` instructions.
- **Parity check coverage:** confirm that any generated or contract-bound skill content is covered by an automated parity test or check that fails when code changes without updating the skill.

## 2. Progressive Disclosure & Word/Token Budget

- **Frontmatter (`Level 1`):**
  - `name` is lowercase kebab-case and matches the containing skill directory.
  - `description` is concise (~1–2 sentences), written in third person, starts with `Use when ...`, and names concrete triggers rather than vague capabilities.
- **`SKILL.md` body (`Level 2`):**
  - Stays within a tight word/line budget (well under 500 lines; flag bloat, repetition, or tutorial prose that the agent already knows).
  - Uses imperative, scannable headings and bullets with zero filler.
- **On-demand resources (`Level 3`):**
  - Large reference tables, templates, or multi-step scripts live in `references/`, `templates/`, or `scripts/` and are explicitly routed to only when needed.

## 3. Negative-Control Tests & Evals

Apply Spindle's metric-validity rule to skill changes:

- **Positive trigger control:** confirm at least one realistic target prompt clearly matches the frontmatter trigger and exercises the skill's core workflow.
- **Negative trigger control:** confirm near-miss prompts outside the skill's scope will not false-trigger it (no overly broad "Use for any coding task" descriptions).
- **Failure-detection control:** confirm any parity test, schema validator, or eval script actually fails on a planted counterexample (such as a renamed flag, oversized `SKILL.md`, or missing frontmatter field) rather than silently passing.

## 4. Plain-English Pros/Cons & Hygiene

- **User-facing decisions:** wherever the skill directs an agent to present options to a human, verify the wording is plain, jargon-free English with clear Pros/Cons per option and a recommended default.
- **No private or hardcoded artifacts:** confirm zero personal paths (`/home/...`, `/Users/...`), private repo names, email addresses, or hardcoded model versions appear in the skill.
- **Executable scripts:** if `scripts/` are bundled, verify they are executable, fail cleanly (`set -euo pipefail` or explicit error handling), and do not mutate files unexpectedly.
