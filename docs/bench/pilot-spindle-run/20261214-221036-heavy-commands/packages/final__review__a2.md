# Review package: a81753938933564123f9c95a83ca1e2fc4c2d406..e24422eec8c50ac249e94c12c0b277c1b56c9e61
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 skills/writing-plans/SKILL.md | 2 +-
 1 file changed, 1 insertion(+), 1 deletion(-)

## Diff
diff --git a/skills/writing-plans/SKILL.md b/skills/writing-plans/SKILL.md
index 163a298..cdfe67d 100644
--- a/skills/writing-plans/SKILL.md
+++ b/skills/writing-plans/SKILL.md
@@ -85,11 +85,11 @@ Set `risk` on every leaf. Tag only when its test holds:
 - The implementer sees only the title, `**Goal:**` line and task section: repeat constraints and signatures. No "see Task N" or TBD.
 - One `Review Focus:` line: at most 5 edge cases, each with a test.
 - No commit steps; the engine commits.
 
 ## Splitting
 
 Split only when `spindle plan check` reports a leaf size problem. Never split maximally. Cut code first when a plan outgrows its spec.
 
 ## Finish
 
-Map each spec requirement to a task. Run `spindle plan check <plan>` until `ok`. Run `spindle start <plan>` and follow the `spindle` skill. Do not stop for approval.
+Map each spec requirement to a task. Run `spindle plan check <plan>` until `ok`. Run `spindle start <plan>` and follow the `spindle` skill. Do not stop for plan approval.
