//go:build unix

package jobs

import (
	"os"
	"strconv"
	"testing"
)

// Stop and KillTagged get no OwnerEnv. That is safe only while the guard
// refuses every process that a harness variable can name as the owner.
func TestGuardCoversEveryHarnessOwner(t *testing.T) {
	t.Setenv("SPINDLE_OWNER", "")
	g := newGuard()
	named := 0
	for _, pid := range ancestors(os.Getpid()) {
		t.Setenv("SPINDLE_TEST_HARNESS_PID", strconv.Itoa(pid))
		o := Options{OwnerEnv: []string{"SPINDLE_TEST_HARNESS_PID"}}
		owner, _ := o.Owner()
		if owner == 0 {
			continue // PID 1 or the user manager, never an owner
		}
		if owner != pid {
			t.Errorf("Owner() = %d, want the ancestor %d", owner, pid)
		}
		named++
		if !g.refusesPID(owner) {
			t.Errorf("the guard lets a kill reach owner %d", owner)
		}
	}
	if named == 0 {
		t.Skip("no ancestor can be an owner here")
	}
}
