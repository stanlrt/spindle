# Metric Validity (Negative-Control Contract)

This contract applies to **every success metric** — not just code unit tests or mutation testing. Use it for automated test suites, lint and architecture gates, UX userflow checks, performance and bundle budgets, data-quality checks, hardware bring-up criteria, and non-software operational checks.

## Core Rule

A success metric is valid **only** when both halves are demonstrated:

1. **Positive control (passes on good output):** the metric passes cleanly on a known-good state.
2. **Negative control (fails on planted failure):** the metric **fails** on at least one concrete planted counterexample representing the real defect class the metric claims to detect.

A metric that has only ever been observed passing proves almost nothing. Silent vacuity is common: a file glob matches zero files, a selector or route drifts onto a fallback view, a mock stubs out the real behavior, or a budget threshold is set so loosely it can never trip.

## Authoring a Valid Metric

1. **Name the failure mode:** state the exact defect, regression, or broken experience the metric must catch.
2. **Build the minimal negative control:** introduce the smallest realistic violation — a broken code path, a violated architecture boundary, a broken userflow step, an oversized asset, a corrupted record, or a missing physical requirement.
3. **Verify failure for the right reason:** run the metric against the negative control and confirm it fails *because of the planted defect*, not due to an unrelated syntax error or setup crash.
4. **Verify clean pass:** remove the planted defect (or apply the fix) and confirm the metric passes cleanly.
5. **Preserve the negative control:** keep the counterexample reproducible alongside the metric (for example, a gate's `plants/` directory, a userflow's `negative_control` field, or a dedicated fixture) so validity can be re-proven later.

## Mandatory Re-Validation Triggers

A valid metric does not stay valid forever. Re-run its negative control(s) whenever any of these three triggers occurs:

1. **Authored or edited:** whenever a metric, gate command, matcher glob, assertion, test helper, or threshold is created or modified.
2. **Substrate or domain drift:** whenever the underlying system changes in a way that could make the metric silently vacuous — including:
   - directory or filename restructures that could cause globs to match zero targets,
   - route, selector, API, schema, or build-pipeline changes that could push mocks or checks off the real execution path,
   - baseline shifts (hardware, dataset, or asset changes) that make a numerical budget trivially satisfied.
3. **Post-land escape:** whenever a defect reaches users or trunk despite a metric that was supposed to block it:
   - convert the escaped defect into a new negative control,
   - run the existing metric against it to confirm the blind spot,
   - tighten or replace the metric until it fails reliably on the negative control and passes on the fix,
   - keep the new negative control permanently alongside the metric so the blind spot cannot return.

## Anti-Patterns to Reject

- Treating zero matched files or zero executed assertions as a green pass.
- Mocking away the exact layer where the failure mode lives.
- Adjusting a threshold upward solely to make a failing check turn green without investigating the regression.
- Claiming a check is "verified" after only seeing it pass, without observing it fail on a counterexample.
