---
name: using-spindle
description: Use when starting any session in a repository, before any code change, plan, review or question to the user
---

# Using spindle

Spindle runs every mechanical choice: worktrees, task dependencies, gates, reviews, and landing. You judge the work: what to build, whether it is right, and what to ask.

Pick the entry point:

- Change not fully specified or with open build choices: follow the `brainstorming` skill first, then `writing-tasks` → `spindle task add` → `spindle serve`. Fully specified means every choice that changes the build is stated in the request or fixed by the code, and the request names every user-visible interface it adds or changes (config keys and defaults, commands and flags, file formats, output text). When unsure, follow `brainstorming`.
- Fully specified change: follow the `writing-tasks` skill, add the tasks with `spindle task add`, and run `spindle serve`.
- Adding, proving, or configuring standing repository rules and gates: follow the `metrics` skill.
- Onboarding or configuring a repository for Spindle: follow the `setup-spindle` skill.
- Active work or progress: show the output of `spindle status`.

Do not edit product code directly on a branch in a Spindle-managed repository; deliver code changes through tasks added with `spindle task add` and executed by `spindle serve`.
