# Review package: 1cf9312a022473a3d9f043278ef31fdf660f92dd..67c6374ae637c51e48dceb89eba7582c34165214
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 pkg/sub/AGENTS.md | 1 +
 1 file changed, 1 insertion(+)

## Instruction files (binding)

These files govern the files in scope. Their rules are binding constraints.
Cite a rule as path:line.

- AGENTS.md
- pkg/sub/AGENTS.md
- pkg/sub/CLAUDE.md

### AGENTS.md
     1  # Root rules
     2  ROOT_RULE: keep functions small.

### pkg/sub/AGENTS.md
     1  # Sub rules
     2  NESTED_RULE: never read a whole collection in one call.
     3  SNAPSHOT_RULE: from the working tree.

### pkg/sub/CLAUDE.md
     1  # Sub rules
     2  NESTED_RULE: never read a whole collection in one call.

## Diff
diff --git a/pkg/sub/AGENTS.md b/pkg/sub/AGENTS.md
index 5bddea2..91eefa8 100644
--- a/pkg/sub/AGENTS.md
+++ b/pkg/sub/AGENTS.md
@@ -1,2 +1,3 @@
 # Sub rules
 NESTED_RULE: never read a whole collection in one call.
+SNAPSHOT_RULE: from the working tree.
