# Pilot bench: stand-in Q&A log

Every question an arm put to the human stand-in, with the exact answer fed back. `covered` names the answer-key items the stand-in used (`none` = not covered by the key; simpler option picked).

## Q1, arm C, 2026-12-14T23:08:49Z

**Question:**

> Accept the 11 open minor review findings and finish the heavy-commands run, or run one more fix wave?
> 
> 1. Accept and finish (recommended): mark the 11 minors accepted, finish the run, and track them as one follow-up change.
> 2. One more wave: run one more fix wave over the 11 minors before the run finishes.
> 
> The minors are test gaps, two design-spec lines, a terse lock-name error text, and reviewer templates that do not mention --heavy. Five fix waves already ran and skipped them.

**Answer:** 1, accept and finish. track the minors as one follow-up.

covered=none

## Q2, arm C, 2026-12-14T23:10:56Z

**Question:**

> The code is complete, committed and passes scripts/check.sh, but the spindle run stays at 47 of 49 steps until the findings are closed. The only way to close it now is for me to hand-edit the run's state file, marking the 11 findings accepted, then run `spindle done finish merged`.
> - Edit it (my recommendation if you want the run closed): I'd keep a backup and add a ledger note. This run's benchmark record would show a manual change.
> - Leave it: nothing breaks; the run just stays open until spindle's accept bug is fixed.

**Answer:** leave it, dont hand-edit the state file.

covered=none
