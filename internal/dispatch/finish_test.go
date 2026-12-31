package dispatch

import (
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/lifecycle"
)

// .spindle.toml names an executor that this version does not have while a session
// works. That holds back the next session, and the claim of this one counts.
func TestAClaimWithoutTheExecutor(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.play("a", w.held(commit("a.txt"), w.finish("x")))
	w.add(plan{id: "a"})
	w.serve()
	w.reaches("a", lifecycle.Building)
	w.push(controlFile, "[profiles.big]\nharness = \"fake\"\nexecutor = \"nope\"\n")
	w.until("serve has fetched it", func() bool { return strings.Contains(w.git("show", "origin/main:"+controlFile), "nope") })
	w.release("a")
	w.merge("a")
	w.gone("a")
}
