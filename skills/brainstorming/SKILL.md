---
name: brainstorming
description: Use when a change is not fully specified, before writing-tasks, when a choice that changes the build is open
---

# Brainstorming

Turn a request into a settled spec with no open questions.

1. Read the project first: code, docs, config, earlier specs on the subject, and any active repository plugin skills declared for brainstorming or planning (surfaced at session start or under `[plugins]` in `.spindle.toml`) that apply to the change's domain or files. Never ask what the code already answers.
2. Route the request. Exactly one route applies; lean to asking:
   - Fully specified: names every added or changed user-visible interface (config keys and defaults, commands and flags, file formats, output text), and the request or code decides every other build choice. Skip questions and design: draft the spec, then go to step 6.
   - Not fully specified, but small: every interface is named and each open choice has an obvious default. Skip questions and design: draft the spec with those defaults, then go to step 6.
   - Anything else (missing interface, or open choice without an obvious default): ask.
3. Ask only questions whose answer changes what gets built, using concise plain text or your native question tool. Batch independent questions together, recommend one option per question, end the turn, and wait for the human's reply. Never guess an answer or continue past an open question.
4. When multiple approaches are plausible, present 2 or 3 approaches with trade-offs and one recommendation.
5. Follow matching plugin brainstorming and planning workflows (for example, visual mockups, userflows, or prototypes from active repository plugins) and record any approved artifacts or plugin outputs in the spec before finalizing. Propose one design the human can approve in one reply.
6. Before finalizing, run one builder-check subagent to read the spec as its builder and list what it would still need to ask. Answer each item in the spec, or ask it.
7. Write the settled spec (for example, `docs/spindle/<slug>/spec.md`) with a `## Decisions` section recording every answer and default and no open questions. Turn standing repository rules into gates with the `metrics` skill, then follow `writing-tasks` to turn the spec into tasks for `spindle task add` and `spindle serve`.
