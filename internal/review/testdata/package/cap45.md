# Review package: HEAD~1..HEAD
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 45 lines per file)
# Context capped (-U10 shown): pkg/sub/long.js

## Files changed
 pkg/other/thing.js |  2 +-
 pkg/sub/fresh.js   | 62 ++++++++++++++++++++++++++++++++++++++++++++++++++++++
 pkg/sub/long.js    |  2 +-
 pkg/sub/widget.js  |  2 +-
 4 files changed, 65 insertions(+), 3 deletions(-)

## Instruction files (binding)

These files govern the files in scope. Their rules are binding constraints.
Cite a rule as path:line.

- AGENTS.md
- pkg/other/AGENTS.md
- pkg/sub/AGENTS.md
- pkg/sub/CLAUDE.md

### AGENTS.md
     1  # Root rules
     2  ROOT_RULE: keep functions small.

### pkg/other/AGENTS.md
     1  SIBLING_RULE: other only.

### pkg/sub/AGENTS.md
     1  # Sub rules
     2  NESTED_RULE: never read a whole collection in one call.

### pkg/sub/CLAUDE.md — identical to pkg/sub/AGENTS.md

## Diff
diff --git a/pkg/other/thing.js b/pkg/other/thing.js
index b973865..9e1de99 100644
--- a/pkg/other/thing.js
+++ b/pkg/other/thing.js
@@ -1 +1 @@
-export const other = 1;
+export const other = 2;
diff --git a/pkg/sub/fresh.js b/pkg/sub/fresh.js
new file mode 100644
index 0000000..37de063
--- /dev/null
+++ b/pkg/sub/fresh.js
@@ -0,0 +1,62 @@
+function fresh() {
+  const fresh1 = 1;
+  const fresh2 = 2;
+  const fresh3 = 3;
+  const fresh4 = 4;
+  const fresh5 = 5;
+  const fresh6 = 6;
+  const fresh7 = 7;
+  const fresh8 = 8;
+  const fresh9 = 9;
+  const fresh10 = 10;
+  const fresh11 = 11;
+  const fresh12 = 12;
+  const fresh13 = 13;
+  const fresh14 = 14;
+  const fresh15 = 15;
+  const fresh16 = 16;
+  const fresh17 = 17;
+  const fresh18 = 18;
+  const fresh19 = 19;
+  const fresh20 = 20;
+  const fresh21 = 21;
+  const fresh22 = 22;
+  const fresh23 = 23;
+  const fresh24 = 24;
+  const fresh25 = 25;
+  const fresh26 = 26;
+  const fresh27 = 27;
+  const fresh28 = 28;
+  const fresh29 = 29;
+  const fresh30 = 30;
+  const fresh31 = 31;
+  const fresh32 = 32;
+  const fresh33 = 33;
+  const fresh34 = 34;
+  const fresh35 = 35;
+  const fresh36 = 36;
+  const fresh37 = 37;
+  const fresh38 = 38;
+  const fresh39 = 39;
+  const fresh40 = 40;
+  const fresh41 = 41;
+  const fresh42 = 42;
+  const fresh43 = 43;
+  const fresh44 = 44;
+  const fresh45 = 45;
+  const fresh46 = 46;
+  const fresh47 = 47;
+  const fresh48 = 48;
+  const fresh49 = 49;
+  const fresh50 = 50;
+  const fresh51 = 51;
+  const fresh52 = 52;
+  const fresh53 = 53;
+  const fresh54 = 54;
+  const fresh55 = 55;
+  const fresh56 = 56;
+  const fresh57 = 57;
+  const fresh58 = 58;
+  const fresh59 = 59;
+  const fresh60 = 60;
+}
# context capped: pkg/sub/long.js (function context over 45 lines; -U10 shown)
diff --git a/pkg/sub/long.js b/pkg/sub/long.js
index d0a3e11..b484cea 100644
--- a/pkg/sub/long.js
+++ b/pkg/sub/long.js
@@ -1,12 +1,12 @@
 function longTail() {
-  let seed = 0;
+  let seed = 1;
   const tail1 = 1;
   const tail2 = 2;
   const tail3 = 3;
   const tail4 = 4;
   const tail5 = 5;
   const tail6 = 6;
   const tail7 = 7;
   const tail8 = 8;
   const tail9 = 9;
   const tail10 = 10;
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
