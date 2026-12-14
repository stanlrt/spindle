# Review package: 42214d767b1d6c4121f979dbe4577b401b8df996..5745ab8d8976eddb887cf2ec8c4eb94309a56458
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/jobs/jobs.go | 7 +++----
 1 file changed, 3 insertions(+), 4 deletions(-)

## Diff
diff --git a/internal/jobs/jobs.go b/internal/jobs/jobs.go
index d3bfd04..efe74ae 100644
--- a/internal/jobs/jobs.go
+++ b/internal/jobs/jobs.go
@@ -161,24 +161,23 @@ func Start(jobsDir, run, step string, argv []string, dir, tree string, deadline
 	return StartExclusive(jobsDir, run, step, argv, dir, tree, deadline, nil)
 }
 
 // StartExclusive is StartWith with only exclusive names.
 func StartExclusive(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, names []string) (*Job, error) {
 	return StartWith(jobsDir, run, step, argv, dir, tree, deadline, StartOptions{Exclusive: names})
 }
 
 // StartWith records a new job like Start, and takes the locks o.Exclusive
 // names before Admit and the child, keeping each until the supervisor returns.
-// Each name must pass ValidExclusive. The supervisor takes each lock before
-// Admit and the child, and keeps it until it returns. A name the parent job
-// holds (SPINDLE_EXCLUSIVE, with the parent alive in jobsDir) is not locked
-// again, so a nested job never waits on its own parent. o.Heavy and o.Env are
+// Each name must pass ValidExclusive. A name the parent job holds
+// (SPINDLE_EXCLUSIVE, with the parent alive in jobsDir) is not locked again,
+// so a nested job never waits on its own parent. o.Heavy and o.Env are
 // recorded as values: Env entries are set in the child's environment.
 // jobs knows no policy; the caller resolves it.
 func StartWith(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, o StartOptions) (*Job, error) {
 	names := o.Exclusive
 	if len(argv) == 0 {
 		return nil, errors.New("jobs: start needs a command")
 	}
 	for _, n := range names {
 		if !ValidExclusive(n) {
 			return nil, fmt.Errorf("jobs: invalid exclusive name %q", n)
