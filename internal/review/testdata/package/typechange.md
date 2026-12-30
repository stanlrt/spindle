# Review package: HEAD~1..HEAD
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 45 lines per file)
# Context capped (-U10 shown): z.js

## Files changed
 a.txt | 2 +-
 z.js  | 2 +-
 2 files changed, 2 insertions(+), 2 deletions(-)

## Diff
diff --git a/a.txt b/a.txt
deleted file mode 100644
index b9bca01..0000000
--- a/a.txt
+++ /dev/null
@@ -1 +0,0 @@
-plain
diff --git a/a.txt b/a.txt
new file mode 120000
index 0000000..1fade9e
--- /dev/null
+++ b/a.txt
@@ -0,0 +1 @@
+z.js
\ No newline at end of file
# context capped: z.js (function context over 45 lines; -U10 shown)
diff --git a/z.js b/z.js
index 0cd46b9..784be64 100644
--- a/z.js
+++ b/z.js
@@ -22,21 +22,21 @@ function longOne() {
   const aa21 = 21;
   const aa22 = 22;
   const aa23 = 23;
   const aa24 = 24;
   const aa25 = 25;
   const aa26 = 26;
   const aa27 = 27;
   const aa28 = 28;
   const aa29 = 29;
   const aa30 = 30;
-  let mark = 0;
+  let mark = 1;
   const bb1 = 1;
   const bb2 = 2;
   const bb3 = 3;
   const bb4 = 4;
   const bb5 = 5;
   const bb6 = 6;
   const bb7 = 7;
   const bb8 = 8;
   const bb9 = 9;
   const bb10 = 10;
