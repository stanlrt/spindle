package fake

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/session"
)

func TestHarnessEndsWhenItsTestIsKilled(t *testing.T) {
	w := world{T: t, dir: newDir(t)}
	owner := self(noTests, ownerEnv+"="+w.dir)
	if _, err := owner.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	var mark, folder string
	w.wait("the session", func() bool {
		data, _ := os.ReadFile(w.path("begun"))
		var whole bool
		mark, folder, whole = strings.Cut(string(data), " ")
		return whole && exists(folder)
	})
	w.wait("the harness and its command", func() bool { return len(marked(mark)) >= 2 })
	_ = owner.Process.Kill()
	_ = owner.Wait()
	w.wait("the end of both", func() bool { return len(marked(mark)) == 0 })
	if exists(folder) {
		t.Error("the folder of the harness is left")
	}
}

func TestStopEndsTheCommandsOfASession(t *testing.T) {
	w := newWorld(t, Script{Steps: []Step{
		Background("sh", "-c", "echo $$ > pid1; sleep 60"),
		Exec("sh", "-c", "sleep 60 & echo $! > pid2.new; mv pid2.new pid2; wait"),
	}})
	r := w.start()
	w.waitFile("pid2")
	w.wait("the first command", func() bool { return exists(w.path("pid1")) })
	w.stop(r)
	// Only the harness itself stays. A killed process may be seen a moment longer.
	w.wait("the end of both commands", func() bool { return len(marked(w.mark)) == 1 })
}

// TestEscapedCommandFailsTheTest starts a command that leaves its process
// group, so that the end of the session does not reach it.
func TestEscapedCommandFailsTheTest(t *testing.T) {
	s := newSpy(t)
	f := Start(s, deadline)
	const escape = `setsid sh -c "touch escaped; exec sleep 61" > /dev/null 2>&1 & until test -e escaped; do sleep 0.01; done`
	f.Play(Rule{Scripts: []Script{{Steps: []Step{Exec("sh", "-c", escape), End()}}}})
	w := world{T: t, Fake: f, h: f.Harness(), dir: newDir(t)}
	w.waitState(w.start(), session.Ended)
	w.wait("the escaped command", func() bool {
		for _, l := range marked(f.mark) {
			if strings.Contains(l.what, "sleep 61") {
				return true
			}
		}
		return false
	})
	s.finish(t, "sleep 61")
	w.wait("the end of the escaped command", func() bool { return len(marked(f.mark)) == 0 })
}

func TestMainFailsTheRunOnALeftover(t *testing.T) {
	left := exec.Command("sleep", "62")
	left.Env = append(os.Environ(), markEnv+"="+runMark+"forgotten")
	code := Main(func() int {
		if err := left.Start(); err != nil {
			t.Fatal(err)
		}
		return 0
	})
	if code != 1 {
		t.Errorf("the run ends with %d, want 1", code)
	}
	if err := left.Wait(); err == nil {
		t.Error("the leftover was not killed")
	}
	if code := Main(func() int { return 0 }); code != 0 {
		t.Errorf("a clean run ends with %d, want 0", code)
	}
}
