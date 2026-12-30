package gate

import (
	"maps"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/trunk"
)

// Each case changes one thing. The wanted answers say which key changes.
func TestKeys(t *testing.T) {
	type world struct {
		gate  Gate
		files map[string]trunk.Entry
		facts Facts
		env   map[string]string
	}
	start := func() *world {
		w := &world{
			gate: Gate{Name: "g", Rule: "R", Cmd: "check", Inputs: []string{"src/**"}, Owns: []string{"tools/check"}, Versions: "v", Env: []string{"LEVEL"},
				Budget: time.Minute, When: AtEdit, Blocks: Proposed, Plants: []Plant{{Name: "p", Patch: []byte("x")}, {Name: "q", Folder: []trunk.File{{Path: "run", Exec: true}}}}},
			files: map[string]trunk.Entry{},
			env:   map[string]string{"LEVEL": "1"},
			facts: Facts{Versions: "1.0\n"},
		}
		for _, p := range []string{"src/a", "src/b", "tools/check", "other", "docs/spindle/tasks/t/task.toml"} {
			w.files[p] = trunk.Entry{Path: p, Mode: "100644", OID: "1"}
		}
		return w
	}
	keys := func(w *world) (result, proof string) {
		w.facts.Entries = nil
		for _, p := range []string{"docs/spindle/tasks/t/task.toml", "docs/spindle/tasks/u/task.toml", "other", "src/a", "src/b", "src/c", "tools/check"} {
			if e, ok := w.files[p]; ok {
				w.facts.Entries = append(w.facts.Entries, e)
			}
		}
		w.facts.Env = func(name string) (string, bool) { v, ok := w.env[name]; return v, ok }
		return w.gate.ResultKey(w.facts), w.gate.ProofKey(w.facts)
	}
	put := func(p, mode, oid string) func(*world) {
		return func(w *world) { w.files[p] = trunk.Entry{Path: p, Mode: mode, OID: oid} }
	}
	result, proof := keys(start())
	if result == proof {
		t.Error("the two keys are equal")
	}
	for _, tc := range []struct {
		name          string
		change        func(*world)
		result, proof bool
	}{
		{"nothing", func(*world) {}, false, false},
		{"content of an input", put("src/a", "100644", "2"), true, false},
		{"mode of an input", put("src/a", "100755", "1"), true, false},
		{"new input", put("src/c", "100644", "1"), true, false},
		{"deleted input", func(w *world) { delete(w.files, "src/b") }, true, false},
		{"file outside the inputs", put("other", "100644", "2"), false, false},
		{"new task", put("docs/spindle/tasks/u/task.toml", "100644", "1"), false, false},
		{"file that implements the check", put("tools/check", "100644", "2"), true, true},
		{"command", func(w *world) { w.gate.Cmd = "check -v" }, true, true},
		{"rule", func(w *world) { w.gate.Rule = "S" }, true, true},
		{"budget", func(w *world) { w.gate.Budget = time.Hour }, true, true},
		{"approval", func(w *world) { w.gate.Blocks = Yes }, false, false},
		{"setup command", func(w *world) { w.facts.Setup = "install" }, true, true},
		{"output of versions", func(w *world) { w.facts.Versions = "1.1\n" }, true, true},
		{"value of a variable", func(w *world) { w.env["LEVEL"] = "2" }, true, true},
		{"empty variable", func(w *world) { w.env["LEVEL"] = "" }, true, true},
		{"missing variable", func(w *world) { delete(w.env, "LEVEL") }, true, true},
		{"another variable", func(w *world) { w.env["HOME"] = "x" }, false, false},
		{"patch", func(w *world) { w.gate.Plants[0].Patch = []byte("y") }, false, true},
		{"name of a plant", func(w *world) { w.gate.Plants[0].Name = "r" }, false, true},
		{"file of a plant", func(w *world) { w.gate.Plants[1].Folder[0].Data = []byte("y") }, false, true},
		{"one plant less", func(w *world) { w.gate.Plants = w.gate.Plants[:1] }, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := start()
			tc.change(w)
			gotResult, gotProof := keys(w)
			if (gotResult != result) != tc.result || (gotProof != proof) != tc.proof {
				t.Errorf("changed: result %t, proof %t; want %t, %t", gotResult != result, gotProof != proof, tc.result, tc.proof)
			}
		})
	}

	t.Run("tasks never count, also for a gate on everything", func(t *testing.T) {
		w := start()
		w.gate.Inputs = []string{"**"}
		before, _ := keys(w)
		w.files = maps.Clone(w.files)
		put("docs/spindle/tasks/u/task.toml", "100644", "1")(w)
		if after, _ := keys(w); after != before {
			t.Error("a new task changed the key")
		}
	})
}

// Without the lengths, a part that moves from one list to the next would give
// the same key.
func TestKeyKeepsPartsApart(t *testing.T) {
	facts := Facts{Env: func(string) (string, bool) { return "", false }}
	a := Gate{Inputs: []string{"a", "b"}}
	b := Gate{Inputs: []string{"a"}, Owns: []string{"b"}}
	c := Gate{Inputs: []string{"ab"}}
	if a.ResultKey(facts) == b.ResultKey(facts) || a.ResultKey(facts) == c.ResultKey(facts) {
		t.Error("two gates share a key")
	}
}
