---
name: using-spindle
description: Use when starting any session in a repository, before any code change, plan, review or question to the user
---

# Using spindle

spindle decides every mechanical choice: step order, models, checks and commits. You judge the work: what to build, whether it is right, and what to ask.

Pick the entry point:

- Change not fully specified: follow the brainstorming skill first, before writing-plans or quick mode. Fully specified means every choice that changes the build is stated in the request or fixed by the code, and the request names every user-visible interface it adds or changes: config keys and defaults, commands and flags, file formats, plan syntax, output text. When unsure, follow the brainstorming skill.
- Fully specified code change with a clear scope: run `spindle new --quick <type> <slug>`, write the one-task plan, then follow the `spindle` skill (the loop).
- Fully specified larger work: follow the writing-plans skill.
- Settled spec for the task graph (`spindle serve`): follow the writing-tasks skill.
- Adding, proving or configuring repository gates and rules: follow the metrics skill.
- Onboarding or configuring a repository for Spindle: follow the setup-spindle skill.
- Active run (check with `spindle status`): follow the `spindle` skill (the loop).

Questions to the user go through `spindle ask` with the `question` template. Do not use a blocking question tool while work is ready.

Never pick a model, a batch or a test scope yourself. `spindle next` prints them.

When the user asks for progress, show the output of `spindle status`.
