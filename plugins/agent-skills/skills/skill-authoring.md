# Agent-Skill Authoring Contract

Author `SKILL.md` files so agents activate them at the right moment, follow them accurately on the first pass, and never waste context tokens on stale or bloated prose.

## 1. Three-Tier Progressive Disclosure

Structure every skill across three explicit loading tiers:

1. **Level 1 — Frontmatter metadata (always in context, ~100 tokens):**
   - Only `name` (lowercase kebab-case, e.g. `writing-tasks` or `setup-spindle`) and `description`.
   - Loaded into every session's system prompt, so every extra word taxes every unrelated conversation.
2. **Level 2 — `SKILL.md` body (loaded on activation, tight word budget):**
   - Keep `SKILL.md` concise, imperative, and scannable — **well under 500 lines** (aim for 50–250 lines).
   - Act as a clear workflow router: state the ordered steps, hard invariants, and explicit pointers to Level 3 resources when needed.
3. **Level 3 — On-demand resources (`references/`, `templates/`, `scripts/`):**
   - Move large lookup tables, schema references, long examples, and multi-step scripts out of `SKILL.md`.
   - Point to them with explicit routing instructions (for example, *"Read `references/schema.md` only when adding a new field."*).
   - Bundle fragile multi-step shell/data transforms as executable scripts in `scripts/` rather than expecting the agent to transcribe inline code from prose.

## 2. Trigger-Only Frontmatter Descriptions

Agents routinely **under-trigger** vague summaries and **over-trigger** broad descriptions. Write `description` strictly as a crisp third-person trigger specification:

- **Start with `Use when ...`:** name the concrete user intents, workflow phases, file patterns, or artifacts that should activate the skill.
- **Third-person, objective phrasing:** avoid `"I can help you..."` or marketing fluff.
- **Explicit boundary when needed:** if two skills are close neighbors, state when *not* to use this one.

```yaml
---
name: setup-spindle
description: Use when onboarding or configuring a repository for Spindle, or tailoring its gates, capabilities, plugins, and merge rules
---
```

## 3. Single Source of Truth (No Hand-Duplicated Docs)

Hand-copying CLI flags, subcommand tables, config schemas, or option enums into `SKILL.md` guarantees silent drift:

- **Generate from code:** when a skill documents commands, flags, or configuration options, generate that section (or reference file) from the code's authoritative definitions and check parity in tests/CI.
- **Prefer live discovery over static lists:** instruct the agent to run `<tool> <subcommand> --help` when exact flag syntax is needed, rather than pasting an entire man page into `SKILL.md`.
- **State invariants, not implementation trivia:** document the rules an agent cannot easily infer from `--help` (ordering, safety guards, dry-run/preview requirements, failure recovery).

## 4. Plain, Jargon-Free User Choices with Pros & Cons

Whenever a skill instructs an agent to ask the user to choose between approaches, modes, or configurations:

- **Use plain English:** explain the practical effect on the user's workflow without unexplained internal jargon or acronyms.
- **Provide concise Pros and Cons for every option:** give 1–2 concrete Pros and Cons per choice and mark one sensible option as `(Recommended)`.
- **Ask only decisions that change the build:** do not ask trivia or questions whose answers are already in the repository.

## 5. Portability & Evaluation-Driven Authoring

- **Zero private leakage:** keep skills free of personal filesystem paths, private repository names, emails, or hardcoded model versions.
- **Baseline before authoring:** test the target task *without* the skill to identify the real failure modes it must prevent.
- **Test triggers and negative controls:** verify that intended prompts activate the skill (positive control) and unrelated near-miss prompts do not (negative control).
