package dispatch

import (
	"strings"
	"testing"
)

// Three tasks need each other. The user only merges.
func TestAChainCompletesWhenTheUserMerges(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ids := []string{"model", "export", "page"}
	for _, id := range ids {
		w.play(id, w.builds(id))
	}
	w.addSerial(plan{id: "model"}, plan{id: "export", needs: []string{"model"}}, plan{id: "page", needs: []string{"export"}})
	w.serve()
	for _, id := range ids {
		w.merge(id)
		w.gone(id)
	}
	w.git("fetch", "-q")
	for _, id := range ids {
		if got := w.git("show", "origin/main:"+id+".txt"); got != "work on "+id {
			t.Errorf("%s.txt on trunk = %q", id, got)
		}
		if runs := w.runs(id); len(runs) != 1 {
			t.Errorf("%s had %d sessions", id, len(runs))
		}
	}
	if left := w.git("ls-tree", "-r", "--name-only", "origin/main", "docs/spindle/tasks/"); left != "" {
		t.Errorf("open tasks are left: %s", left)
	}
	prompt := w.runs("export")[0].Texts[0]
	if want := "<interface task=\"model\">\nthe file model.txt\n</interface>"; !strings.Contains(prompt, want) {
		t.Errorf("the prompt lacks the interface of the task before:\n%s", prompt)
	}
	if n := len(w.fake.Runs()); n != len(ids) {
		t.Errorf("%d sessions, want %d", n, len(ids))
	}
}
