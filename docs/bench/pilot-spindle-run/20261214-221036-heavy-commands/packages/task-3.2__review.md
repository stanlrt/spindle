# Review package: a47d0a8dacd525b6aaf430b5fe1cdb3f0238478a..42369fd9d3556f7588bc1bbaa642ceabc96e8601
# Scoped to: :(literal)internal/shellcheck/command.go :(literal)internal/shellcheck/command_test.go
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/shellcheck/command.go      | 2 +-
 internal/shellcheck/command_test.go | 2 +-
 2 files changed, 2 insertions(+), 2 deletions(-)

## Diff
diff --git a/internal/shellcheck/command.go b/internal/shellcheck/command.go
index c4c96fe..f388c49 100644
--- a/internal/shellcheck/command.go
+++ b/internal/shellcheck/command.go
@@ -12,21 +12,21 @@ import (
 	"time"
 
 	"github.com/stanlrt/spindle/internal/cli"
 	"github.com/stanlrt/spindle/internal/model"
 	"github.com/stanlrt/spindle/internal/runbind"
 	"github.com/stanlrt/spindle/internal/state"
 )
 
 const (
 	maxInput = 1 << 20
-	message  = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --exclusive <name> -- <cmd>"
+	message  = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --heavy -- <cmd> for a heavy command, or spindle run --exclusive <name> -- <cmd>"
 
 	backgroundMessage = "spindle: a run is active, so a background or watcher command is refused here: it outlives the step and nothing reads its result. Use: spindle run --step <step> -- <cmd>, then spindle wait <job>"
 	pipeMessage       = "spindle output is short; run it whole"
 )
 
 // Test seams: the input stream, the time budget and the run probe.
 var (
 	stdin     io.Reader = os.Stdin
 	budget              = 200 * time.Millisecond
 	activeRun           = runActive
diff --git a/internal/shellcheck/command_test.go b/internal/shellcheck/command_test.go
index bb78d82..9d26ffe 100644
--- a/internal/shellcheck/command_test.go
+++ b/internal/shellcheck/command_test.go
@@ -40,21 +40,21 @@ func TestRegisterCallDecoderOnce(t *testing.T) {
 	saved := decoders
 	t.Cleanup(func() { decoders = saved })
 	decoders = nil
 	RegisterCallDecoder(sameDecoder)
 	RegisterCallDecoder(sameDecoder)
 	if len(decoders) != 1 {
 		t.Fatalf("len(decoders) = %d after two registrations, want 1", len(decoders))
 	}
 }
 
-const wantMsg = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --exclusive <name> -- <cmd>\n"
+const wantMsg = "spindle: a run is active, so raw flock is refused: a forked child keeps the lock after its parent stops. Use: spindle run --heavy -- <cmd> for a heavy command, or spindle run --exclusive <name> -- <cmd>\n"
 
 // runCheck runs the command in dir with in on stdin.
 func runCheck(t *testing.T, dir, in string) (int, string) {
 	t.Helper()
 	t.Chdir(dir)
 	savedStdin := stdin
 	stdin = strings.NewReader(in)
 	t.Cleanup(func() { stdin = savedStdin })
 	var out, errb bytes.Buffer
 	code := CheckShellCommand().Run(context.Background(), nil, &out, &errb)
