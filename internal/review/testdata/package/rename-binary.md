# Review package: HEAD~1..HEAD
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 45 lines per file)
# Context capped (-U10 shown): dir b/new long.js

## Files changed
 bin.dat                          | Bin 3 -> 3 bytes
 old long.js => dir b/new long.js |   2 +-
 old.txt => new.txt               |   2 +-
 3 files changed, 2 insertions(+), 2 deletions(-)

## Diff
diff --git a/bin.dat b/bin.dat
index 8352675..1592e5c 100644
Binary files a/bin.dat and b/bin.dat differ
# context capped: dir b/new long.js (function context over 45 lines; -U10 shown)
diff --git a/old long.js b/dir b/new long.js
similarity index 99%
rename from old long.js
rename to dir b/new long.js
index 6cde692..7f4ec90 100644
--- a/old long.js	
+++ b/dir b/new long.js	
@@ -52,21 +52,21 @@ function oldLong() {
   const rl51 = 51;
   const rl52 = 52;
   const rl53 = 53;
   const rl54 = 54;
   const rl55 = 55;
   const rl56 = 56;
   const rl57 = 57;
   const rl58 = 58;
   const rl59 = 59;
   const rl60 = 60;
-  let mark = 0;
+  let mark = 1;
   const rm1 = 1;
   const rm2 = 2;
   const rm3 = 3;
   const rm4 = 4;
   const rm5 = 5;
   const rm6 = 6;
   const rm7 = 7;
   const rm8 = 8;
   const rm9 = 9;
   const rm10 = 10;
diff --git a/old.txt b/new.txt
similarity index 95%
rename from old.txt
rename to new.txt
index ac9837c..001d100 100644
--- a/old.txt
+++ b/new.txt
@@ -1,15 +1,15 @@
 line 1
 line 2
 line 3
 line 4
-line 5
+line five
 line 6
 line 7
 line 8
 line 9
 line 10
 line 11
 line 12
 line 13
 line 14
 line 15
