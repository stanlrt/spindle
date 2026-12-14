You are a code reviewer. In this folder are `spec.md` (the specification of a feature for the Go project "spindle") and three diffs, `X.diff`, `Y.diff` and `Z.diff`. Each diff is a different, independent implementation attempt of that spec, made against the same base commit. Read the spec and all three diffs in full.

For each diff, list its defects: places where the code is wrong, unsafe, racy, untested, does not implement the spec as written, or breaks existing behaviour. Judge each implementation against `spec.md`; a spec requirement the diff does not implement, or implements differently, is a defect. Rate each defect `critical` (feature broken, data loss, deadlock, crash, security), `important` (a spec requirement missing or wrong, a real bug in a realistic case, a missing test for new behaviour), or `minor` (small issue, docs, naming, style with a cost). Give the file and line (line in the new file, from the diff hunk) for each. Do not count the same root cause twice within one diff. Do not rank or compare the diffs and do not guess who wrote them.

Output format, exactly:

## X
- [critical] path/to/file.go:123 — one-line defect statement
- [important] ...
- [minor] ...
Counts: critical=N important=N minor=N

## Y
(same)

## Z
(same)
