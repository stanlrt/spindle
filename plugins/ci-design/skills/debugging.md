# Debugging Contract

Isolate and prove the root cause before changing production code.

1. **Reproduce deterministically first:** capture the exact command, inputs, environment, and complete error output. Do not speculate from partial snippets or truncated logs.
2. **Read the enclosing system, not just the diff:** inspect callers, state lifecycle, configuration, and recent changes around the failing path until you can state a falsifiable root-cause hypothesis.
3. **Confirm the cause with evidence:** check logs, traces, or minimal probes that distinguish your hypothesis from competing explanations. Avoid shotgun edits, widened retries, or silencing diagnostics.
4. **Lock the bug with a negative control:** write the smallest regression check or planted counterexample that fails for the exact defect before your fix and passes once the root cause is repaired.
5. **Fix the root cause and audit siblings:** apply the minimal structural fix, check whether sibling code paths share the same defect class, and verify with both fast tiers (`edited`/`affected`) and landing checks (`full`).
