# Churn hotfix

Goal: cut wasted agent tokens and controller wake-ups until the v2 redesign. Each requirement names the dogfood gaps it closes (`.spindle/notes/fix-pr-dogfood-gaps.md`, statechart run 20261214-024710-statechart).

## Requirements

R1. Parent checks wait for writers (gaps 27, 56, 58). A parent check is not issued while a running writer step has a file in the parent's scope. It is issued once that writer ends.

R2. No fix round from a stale failure (gaps 71, 74, 80). When a failed code check or parent check ran on a tree that is older than a later change to a file in its scope, the engine re-runs the check. It does not open a fix round, and the fix ladder does not climb.

R3. The first fix rung prints the model it resumes (gap 66a). When a fix step resumes the last writer, the printed model is that writer's recorded model.

R4. An undispatched writer stops holding a slot (gaps 47, 78). A writer step counts toward `max_writers` while it is dispatched, or while it is issued and younger than the undispatched threshold. After that, it no longer counts.

R5. The engine stops stale jobs itself (seams gap 58, gap 70). A live job whose scope changed is stopped by the engine during its pass, with a ledger line that names the job, the step and the reason. No `job-<id>/stop` control step reaches the controller.

R6. Status reads live jobs (gap 61). Every status write counts a step with a live job as running, including writes from `done` and `ask`.

R7. `spindle check` lists only what the controller can act on (gap 70). It prints issued steps and undispatched lines, and otherwise one line telling the controller to run `spindle next`. It never names a step that `next` has not issued.

R8. `spindle wait` wakes only on new work (progress gap). It wakes when a ready or human step id appears that was not ready before, when a waited job ends, or when the run finishes. Ledger growth alone and step ids that leave the ready set do not wake it.

R9. The status line does not alarm for controller work (gap 81). A `human/fix-waves` or `human/parent-*` step shows as controller work, not as "needs you".

R10. Prose plan edits need no review (gaps 50, 59, 62, 82). A plan change that alters only prose (task text outside the `spindle-task` blocks, outside headings and outside the preamble keys) is a new change kind, `prose`. The engine adopts it with a ruling and opens no plan review. A plan review that is still needed gets the previous adopted plan as an input, and its template says to review only the changed tasks.

R11. Final re-reviews are scoped to the fix wave (gaps 44, 85). After a fix wave, a final re-review covers the commits since the wave started and the open findings, not the whole branch. A refactor re-review runs only when the last refactor attempt failed or left open findings.

R12. Every fixer brief has a run line (gaps 75, 84, 86). Parent fix briefs carry the parent's integration test as a `spindle run` line. `final/fix-N` briefs carry the gate commands as `spindle run` lines.

R13. Reviewers rate wrong instructions as important (gap 83). The task-reviewer, final-reviewer and refactor-reviewer templates say that a wrong or ambiguous instruction in a skill, template, prompt or hook message is an important finding.

R14. Metrics record dispatch time (measurement). Each metrics entry records the dispatch time, so wait time (issue to dispatch) and run time (dispatch to end) can be compared between runs.

## Out of scope

Snapshot trees per check, write attribution for plan edits, machine policy as config (gap 67) and the v2 cuts.
