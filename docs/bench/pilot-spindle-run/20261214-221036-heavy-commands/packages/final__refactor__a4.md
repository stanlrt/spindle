# Review package: 83da5e6335ddc779ecf5b24e1635d24cc8d40222..42214d767b1d6c4121f979dbe4577b401b8df996
# (no-commit model: changes are uncommitted in the working tree)
# Context: each hunk shows its whole enclosing function (cap: 400 lines per file)

## Files changed
 internal/jobs/jobs.go | 11 +++++------
 internal/jobs/wait.go |  2 +-
 2 files changed, 6 insertions(+), 7 deletions(-)

## Diff
diff --git a/internal/jobs/jobs.go b/internal/jobs/jobs.go
index 9fb0ac7..d3bfd04 100644
--- a/internal/jobs/jobs.go
+++ b/internal/jobs/jobs.go
@@ -153,33 +153,32 @@ type StartOptions struct {
 // Start records a new job, starts its supervisor detached and returns at once.
 // deadline is the job's budget. Start itself accepts zero, which means no
 // deadline, but `spindle run` rejects a non-positive deadline. run is the run
 // token (see RunToken); the job's environment carries it, the step, the job id
 // and the owner (see Owner). The record's
 // Deadline stays zero until the child starts; the supervisor then sets it to
 // start + budget, so queue time does not use the budget up.
 func Start(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration) (*Job, error) {
 	return StartExclusive(jobsDir, run, step, argv, dir, tree, deadline, nil)
 }
 
-// StartExclusive is Start with exclusive names: the supervisor takes each
-// lock (see ValidExclusive for the names) before Admit and the child, and
-// keeps it until it returns. A name the parent job holds (SPINDLE_EXCLUSIVE,
-// with the parent alive in jobsDir) is not locked again, so a nested job
-// never waits on its own parent.
+// StartExclusive is StartWith with only exclusive names.
 func StartExclusive(jobsDir, run, step string, argv []string, dir, tree string, deadline time.Duration, names []string) (*Job, error) {
 	return StartWith(jobsDir, run, step, argv, dir, tree, deadline, StartOptions{Exclusive: names})
 }
 
 // StartWith records a new job like Start, and takes the locks o.Exclusive
 // names before Admit and the child, keeping each until the supervisor returns.
-// A name the parent job holds is not locked again. o.Heavy and o.Env are
+// Each name must pass ValidExclusive. The supervisor takes each lock before
+// Admit and the child, and keeps it until it returns. A name the parent job
+// holds (SPINDLE_EXCLUSIVE, with the parent alive in jobsDir) is not locked
+// again, so a nested job never waits on its own parent. o.Heavy and o.Env are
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
diff --git a/internal/jobs/wait.go b/internal/jobs/wait.go
index 6c28056..7e61f04 100644
--- a/internal/jobs/wait.go
+++ b/internal/jobs/wait.go
@@ -81,30 +81,30 @@ func lookupJob(dirs []string, id string) (Job, bool, error) {
 // settle reports whether job j, a record read moments ago, has ended, and
 // returns the record to judge it by. A record with Ended has ended. One with
 // no live process is reread first: the supervisor writes the end record and
 // then exits, so a job that ended after the first read has its exit code in
 // the fresh copy. Only a fresh record that still has no Ended is lost.
 func settle(dirs []string, j Job) (Job, bool, error) {
 	if j.Ended != nil {
 		return j, true, nil
 	}
 	if Alive(j) {
 		return j, false, nil
 	}
 	fresh, ok, err := lookupJob(dirs, j.ID)
 	if err != nil {
 		return j, false, err
 	}
 	if !ok {
 		return j, true, nil
 	}
-	// A record read before StartExclusive wrote the supervisor's pid is a
+	// A record read before StartWith wrote the supervisor's pid is a
 	// live job, not an ended one.
 	if fresh.Ended == nil && Alive(fresh) {
 		return fresh, false, nil
 	}
 	return fresh, true, nil
 }
 
 // printEnded writes one line per ended job and returns the first non-zero
 // exit code in argument order, else 0.
 func printEnded(jobs []Job, w io.Writer) int {
