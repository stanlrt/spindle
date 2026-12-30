# Debugging Skill

Before editing code to fix a failing test or gate:

1. Reproduce the failure deterministically and read the full error output.
2. Isolate the root cause in the code path rather than patching symptoms.
3. Capture the bug in a minimal regression test that fails before the fix and passes after it.
