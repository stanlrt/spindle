---
name: brainstorming
description: Use when a change is not fully specified: before writing-plans or quick mode, when a choice that changes the build is open
---

# Brainstorming

Turn a request into a spec with no open questions.

1. Read the project first: code, docs, config and earlier specs on the subject. Never ask what the code already answers.
2. Run `spindle new <type> <slug>` for the spec path.
3. Route the request. Exactly one route applies; lean to asking:
   - Fully specified: it names every user-visible interface the change adds or changes (config keys and their defaults, commands and flags, file formats, plan syntax, output text), and the request or the code decides every other choice that changes the build. Skip the questions and the design: draft the spec, then go to step 7.
   - Not fully specified, but small: every interface is named and each open choice has an obvious default. Skip the questions and the design: draft the spec with those defaults, then go to step 7.
   - Anything else (an interface is missing, or an open choice has no obvious default): ask.
4. Ask only questions whose answer changes what gets built. Use `spindle ask` with the `question` template. Put independent questions in one file. Each question recommends one option. `spindle ask` checks, renders and logs the question. Then end the turn and wait for the human's reply. Never guess an answer. Never continue past an open question.
5. When more than one approach is plausible, ask about them in their own question through `spindle ask`: 2 or 3 approaches, the trade-offs of each, one recommendation.
6. Propose one design through `spindle ask` that the human can approve in one reply.
7. Before the spec is final, start one builder-check subagent. It reads the spec as its builder and lists what it would still need to ask. Answer each item in the spec, or ask it.
8. Write the spec to the path from step 2. It has a `## Decisions` section that records each answer and each default taken. It has no open questions. Turn standing repository rules into gates with the `metrics` skill.
9. A one-task change: run `spindle new --quick <type> <slug>`, write the one-task plan, copying the spec's `## Decisions` into the plan's task section (the implementer sees only that section), then follow the `spindle` skill. Larger work: follow the writing-plans skill, or the writing-tasks skill when dispatching through the task graph.

Visual work (design spec §5.3, docs/specs/2026-12-13-spindle-design.md): when the repo has UI code, build the mock and the preview from its real components; otherwise build a standalone mock. Record the approved files in the spec.
