package state

import "testing"

// TestUnarchived: the step id of a Steps key is the key without its archive
// suffix; an unarchived key is its own id.
func TestUnarchived(t *testing.T) {
	for key, want := range map[string]string{
		"task-1/code-check":    "task-1/code-check",
		"task-1/code-check@r2": "task-1/code-check",
		"final/fix-1@r1":       "final/fix-1",
		"plan-review@r10":      "plan-review",
	} {
		if got := Unarchived(key); got != want {
			t.Errorf("Unarchived(%q) = %q, want %q", key, got, want)
		}
		if Archived(key) != (key != want) {
			t.Errorf("Archived(%q) disagrees with Unarchived", key)
		}
	}
}
