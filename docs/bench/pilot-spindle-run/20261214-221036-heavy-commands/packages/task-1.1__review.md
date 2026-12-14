# Review package: 8052235050aeb27a8be695a44a72ee55c43fdf94..a47d0a8dacd525b6aaf430b5fe1cdb3f0238478a
# Scoped to: :(literal)internal/model/exclusive.go :(literal)internal/model/exclusive_test.go :(literal)internal/jobs/exclusive.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/jobs/exclusive.go       | 14 +++-----------
 internal/model/exclusive.go      | 20 ++++++++++++++++++++
 internal/model/exclusive_test.go | 19 +++++++++++++++++++
 3 files changed, 42 insertions(+), 11 deletions(-)

## Diff
diff --git a/internal/jobs/exclusive.go b/internal/jobs/exclusive.go
index 44f7e40..3c0f010 100644
--- a/internal/jobs/exclusive.go
+++ b/internal/jobs/exclusive.go
@@ -1,53 +1,45 @@
 package jobs
 
 import (
 	"context"
 	"crypto/sha256"
 	"encoding/hex"
 	"encoding/json"
 	"fmt"
 	"os"
 	"path/filepath"
-	"regexp"
 	"slices"
 	"strings"
 	"time"
 
 	"github.com/stanlrt/spindle/internal/flock"
+	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/state"
 	"github.com/stanlrt/spindle/internal/workspace"
 )
 
 // envExclusive lists the exclusive names a job holds plus the ones its
 // parent holds: sorted, comma-separated. A nested job reads it to know which
 // of its names are already held by the job that started it.
 const envExclusive = "SPINDLE_EXCLUSIVE"
 
 // hostDir gives the per-user directory that holds the exclusive lock files.
 // Tests replace it.
 var hostDir = workspace.HostDir
 
 // exclusivePoll is how often a job waiting for an exclusive lock tries again.
 var exclusivePoll = 2 * time.Second
 
-var exclusiveName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
-
-// ValidExclusive reports whether arg is a name (1-64 characters of
-// [a-z0-9._-] starting with a letter or digit) or an absolute, clean path
-// without a comma. SPINDLE_EXCLUSIVE splits on commas, so a comma would
-// hide the path from a nested job.
+// ValidExclusive is model.ValidExclusive.
 func ValidExclusive(arg string) bool {
-	if filepath.IsAbs(arg) {
-		return filepath.Clean(arg) == arg && !strings.Contains(arg, ",")
-	}
-	return exclusiveName.MatchString(arg)
+	return model.ValidExclusive(arg)
 }
 
 // exclusivePath maps a name to <hostDir>/exclusive/<name>.lock and returns an
 // absolute path unchanged.
 func exclusivePath(arg string) (string, error) {
 	if !ValidExclusive(arg) {
 		return "", fmt.Errorf("jobs: invalid exclusive name %q", arg)
 	}
 	if filepath.IsAbs(arg) {
 		return arg, nil
diff --git a/internal/model/exclusive.go b/internal/model/exclusive.go
new file mode 100644
index 0000000..d55409e
--- /dev/null
+++ b/internal/model/exclusive.go
@@ -0,0 +1,20 @@
+package model
+
+import (
+	"path/filepath"
+	"regexp"
+	"strings"
+)
+
+var exclusiveName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
+
+// ValidExclusive reports whether arg is a name (1-64 characters of
+// [a-z0-9._-] starting with a letter or digit) or an absolute, clean path
+// without a comma. SPINDLE_EXCLUSIVE splits on commas, so a comma would
+// hide the path from a nested job.
+func ValidExclusive(arg string) bool {
+	if filepath.IsAbs(arg) {
+		return filepath.Clean(arg) == arg && !strings.Contains(arg, ",")
+	}
+	return exclusiveName.MatchString(arg)
+}
diff --git a/internal/model/exclusive_test.go b/internal/model/exclusive_test.go
new file mode 100644
index 0000000..3ce6b2d
--- /dev/null
+++ b/internal/model/exclusive_test.go
@@ -0,0 +1,19 @@
+package model
+
+import (
+	"strings"
+	"testing"
+)
+
+func TestValidExclusive(t *testing.T) {
+	for _, ok := range []string{"go-heavy", "a.b_c", "9x", "/tmp/go-heavy.lock", strings.Repeat("a", 64)} {
+		if !ValidExclusive(ok) {
+			t.Errorf("ValidExclusive(%q) = false, want true", ok)
+		}
+	}
+	for _, bad := range []string{"", "-x", "A", "a/b", "rel/x.lock", "/tmp/../x", strings.Repeat("a", 65), "/tmp/a,b.lock"} {
+		if ValidExclusive(bad) {
+			t.Errorf("ValidExclusive(%q) = true, want false", bad)
+		}
+	}
+}
