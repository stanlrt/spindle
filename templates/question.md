# Question template

Use this template when you must ask the human a question through spindle.

## When to ask

Ask only about a real decision. A real decision has two or more valid answers, and the choice changes the result. Do not ask about mechanical choices that spindle or the code already settles. Do not ask when work is ready to continue. Record the question, then keep working on the parts that do not depend on the answer.

## The question file

Write a TOML file with these keys:

- `id`: a kebab-case slug of at most five words.
- `question`: the question, in one or two short sentences.
- `context`: what the reader needs to understand the question. It reads alone.
- `[[option]]`: one table per answer. Each option has:
  - `label`: a short name, unique within the question.
  - `summary`: what choosing this option means.
  - `pros` and `cons`: required, non-empty lists of short statements.
  - `recommended`: `true` for exactly one option, which must be the first option.
  - `why`: required on the recommended option only. It states the reason for the recommendation.
  - `[option.consequences]`: at least one of these dimensions:
    - `user_experience`
    - `security`
    - `performance`
    - `cost`
    - `maintenance`
    - `reversibility`

## Rules

- An open question has no options. Use an open question only when you cannot name the answers.
- Otherwise give at least two options.
- Mark exactly one option as recommended, and list it first. Give it a `why`.
- Give at least one consequence dimension for every option.
- Keep every sentence at 25 words or fewer.
- Write one idea per sentence.
- Use active voice.
- Make `context` understandable without the rest of the run.
- Include technical detail only when the question is about that detail.

## Recording the question

Run `spindle ask <file> [--blocks <ids>]`. The command records the question and never blocks. Pass `--blocks` with a comma-separated list of the step or task ids that cannot continue until the answer arrives.

## The answer file

The human answers in a file with `+++` TOML front matter. The rules follow the question's type:

- A question with options: `choice = <n>` is required, where `<n>` is the option number counted from 1. `note = "..."` is optional.
- An open question (no options): `note = "..."` is required. It takes no `choice`.

Set `accept = true` only for fix-wave or parent questions. Otherwise leave it out.

Then close the question:

```text
spindle done human/<id> answered --file <answer.md>
```

## Example

```toml
id = "retry-policy"
question = "Should failed jobs retry automatically?"
context = "A job can fail on a flaky network. Retries hide transient faults but can repeat side effects."

[[option]]
label = "Retry twice"
summary = "Retry a failed job two times with a short delay before it fails the run."
pros = ["Recovers from transient faults.", "Needs no human action for flaky failures."]
cons = ["Can repeat side effects that are not idempotent."]
recommended = true
why = "Most failures in this project are transient, and the jobs are idempotent."

[option.consequences]
user_experience = "Fewer failed runs reach the human."
performance = "Each failed job runs up to two more times."
maintenance = "One retry setting to tune."
reversibility = "Set the retry count to zero to undo it."

[[option]]
label = "Never retry"
summary = "Fail a job on its first error and wait for the human."
pros = ["Every failure is visible and explicit."]
cons = ["Every transient fault needs a human."]
recommended = false

[option.consequences]
user_experience = "Every failure stops the run."
maintenance = "No retry logic to maintain."
reversibility = "Add retries later without changing the data."
```

Writing rules adapted from danyuchn/asd-ste100-skill (MIT).
