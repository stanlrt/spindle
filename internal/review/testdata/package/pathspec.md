# Review package: HEAD~1..HEAD
# Scoped to: pkg/sub/widget.js
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 pkg/sub/widget.js | 2 +-
 1 file changed, 1 insertion(+), 1 deletion(-)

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

### pkg/sub/CLAUDE.md — identical to pkg/sub/AGENTS.md

## Diff
diff --git a/pkg/sub/widget.js b/pkg/sub/widget.js
index 4fff8c6..099330c 100644
--- a/pkg/sub/widget.js
+++ b/pkg/sub/widget.js
@@ -1,29 +1,29 @@
 function renderPanel(items) {
   const before1 = 1;
   const before2 = 2;
   const before3 = 3;
   const before4 = 4;
   const before5 = 5;
   const before6 = 6;
   const before7 = 7;
   const before8 = 8;
   const before9 = 9;
   const before10 = 10;
   const before11 = 11;
   const before12 = 12;
   wrapWithKey(items, () => {
-    let count = 0;
+    let count = items.length;
   });
   const after1 = 1;
   const after2 = 2;
   const after3 = 3;
   const after4 = 4;
   const after5 = 5;
   const after6 = 6;
   const after7 = 7;
   const after8 = 8;
   const after9 = 9;
   const after10 = 10;
   const after11 = 11;
   const after12 = 12;
 } // end renderPanel
