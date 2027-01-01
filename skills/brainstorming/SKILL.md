---
name: brainstorming
description: Use when a change is not fully specified: before writing-plans or quick mode, when a choice that changes the build is open
---

# Brainstorming

Turn a request into a spec with no open questions.

1. Read the project first: code, docs, config, earlier specs on the subject, and any active repository plugin skills declared for brainstorming or planning (surfaced at session start or under `[plugins]` in `.spindle.toml`) that apply to the change's domain or files. Never ask what the code already answers.
2. Run `spindle new <type> <slug>` for the spec path.
3. Route the request. Exactly one route applies; lean to asking:
   - Fully specified: names every added or changed user-visible interface (config keys and defaults, commands and flags, file formats, plan syntax, output text), and the request or code decides every other build choice. Skip questions and design: draft the spec, then go to step 8.
   - Not fully specified, but small: every interface is named and each open choice has an obvious default. Skip questions and design: draft the spec with those defaults, then go to step 8.
   - Anything else (missing interface, or open choice without an obvious default): ask.
4. Ask only questions whose answer changes what gets built. Use `spindle ask` with the `question` template. Put independent questions in one file. Each question recommends one option. `spindle ask` checks, renders and logs the question. End the turn and wait for the human's reply. Never guess an answer or continue past an open question.
5. When more than one approach is plausible, ask through `spindle ask`: 2 or 3 approaches, trade-offs of each, one recommendation.
6. Follow matching plugin brainstorming and planning workflows (for example, visual mockups, userflows, or prototypes from active repository plugins) and record any approved artifacts or plugin outputs in the spec before finalizing.
7. Propose one design through `spindle ask` that the human can approve in one reply.
8. Before the spec is final, start one builder-check subagent to read the spec as its builder and list what it would still need to ask. Answer each item in the spec, or ask it.
9. Write the spec to the path from step 2, with a `## Decisions` section recording every answer and default and no open questions. Turn standing repo rules into gates with the `metrics` skill.
10. One-task change: run `spindle new --quick <type> <slug>`, write the one-task plan copying `## Decisions` into the task section, then follow the `spindle` skill. Larger work: follow `writing-plans`, or `writing-tasks` for the task graph.
