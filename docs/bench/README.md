# Bench data

`2026-12-13-engine-core-run.csv`: the engine-core plan run on the legacy flow
(Haiku implementers, Sonnet on escalation, Opus reviewers). Numbers come from
harness subagent notifications: tokens are cumulative per agent across its
runs; durations are summed per run. Not a controlled benchmark: n=15 tasks,
the plan changed mid-run, the controller issued rulings. Use as a baseline
for the replay bench (order of work step 7). From Task 13 on, writers start
on Sonnet by controller decision (hard modules), so later rows are not
comparable to Haiku rows.
