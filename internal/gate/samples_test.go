package gate

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/tomlread"
	"github.com/stanlrt/spindle/internal/trunk"
)

// TestSamples runs one and the same suite on three repositories that have
// nothing in common: a compiled program, a package of scripts and a circuit
// board. Only their files and gates differ. A tool that is missing on this
// machine fails the suite.
func TestSamples(t *testing.T) {
	samples, err := os.ReadDir("testdata/samples")
	if err != nil {
		t.Fatal(err)
	}
	var patches, binaries, offline, setups, tasks int
	for _, s := range samples {
		t.Run(s.Name(), func(t *testing.T) {
			sample := newSample(t, s.Name())
			sample.overlaps()
			sample.selection()
			tasks += sample.tasks()
			if sample.setup != "" {
				setups++
			}
			for _, g := range sample.gates {
				offline += sample.proof(g)
				sample.uselessGate(g)
				for _, p := range g.Plants {
					if len(p.Folder) == 0 {
						patches++
					} else if sample.changesBinary(g, p) {
						binaries++
					}
				}
			}
			sample.wantUntouched()
		})
	}
	if t.Failed() {
		return
	}
	if len(samples) != 3 || patches == 0 || binaries == 0 || setups == 0 || tasks == 0 || offline != 1 {
		t.Errorf("%d samples with %d patches, %d commands that change a binary file, %d setup commands, %d tasks and %d runs while the other machine was offline; want 3, 1 and some of each other", len(samples), patches, binaries, setups, tasks, offline)
	}
}

type sample struct {
	*project
	folders []Folder
	gates   []Gate
	entries []trunk.Entry
	state   trunk.State
	setup   string
}

func (s *sample) prover() Prover {
	pr := s.project.prover()
	pr.Setup = s.setup
	return pr
}

func newSample(t *testing.T, name string) *sample {
	t.Helper()
	rig := t.TempDir()
	if err := os.CopyFS(rig, os.DirFS("testdata/rig")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(rig, "offline"), "")
	t.Setenv("RIG", rig)
	s := &sample{project: newProject(t, filepath.Join("testdata/samples", name))}
	ctx := context.Background()
	files, err := s.trunk.Files(ctx, s.commit, Dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.entries, err = s.trunk.Entries(ctx, s.commit); err != nil {
		t.Fatal(err)
	}
	if s.state, err = s.trunk.Read(ctx, s.commit); err != nil {
		t.Fatal(err)
	}
	control := &tomlread.File{Name: "docs/spindle/control.toml"}
	if top, ok := control.Open(s.state.Control); ok {
		s.setup = top.Text("setup")
	}
	wantProblems(t, control.Problems)
	folders, problems := Folders(files)
	wantProblems(t, problems)
	s.folders = folders
	for _, f := range s.folders {
		s.gates = append(s.gates, parse(t, f))
	}
	if len(s.gates) == 0 {
		t.Fatal("the sample has no gate")
	}
	return s
}

// tasks checks the open tasks and that each gate they name is there. It returns
// their number.
func (s *sample) tasks() int {
	s.t.Helper()
	for _, f := range s.state.Folders {
		open, problems := task.Parse(f)
		wantProblems(s.t, problems)
		for _, a := range open.Accept {
			if a.Gate != "" && !slices.Contains(names(s.gates), a.Gate) {
				s.t.Errorf("the task %s names the gate %q, which is missing", open.ID, a.Gate)
			}
		}
	}
	return len(s.state.Folders)
}

// overlaps checks that each gate was compared with those before it.
func (s *sample) overlaps() {
	s.t.Helper()
	for i, f := range s.folders {
		_, problems := Comparisons(f, Overlaps(s.gates[i], s.gates[:i]))
		wantProblems(s.t, problems)
	}
}

// selection checks that a gate runs again exactly when one of its inputs
// changed.
func (s *sample) selection() {
	s.t.Helper()
	facts := Facts{Entries: s.entries, Setup: s.setup, Env: os.LookupEnv}
	if got := Select(s.gates, []string{"README.md", "docs/spindle/tasks/x/task.toml"}, true); len(got) != 0 {
		s.t.Errorf("a change outside all inputs selects %q", names(got))
	}
	for _, g := range s.gates {
		key := g.ResultKey(facts)
		covered := 0
		for i, e := range s.entries {
			changed := facts
			changed.Entries = slices.Clone(s.entries)
			changed.Entries[i].OID = "changed"
			selected := slices.Contains(names(Select(s.gates, []string{e.Path}, true)), g.Name)
			if selected {
				covered++
			}
			if again := g.ResultKey(changed) != key; again != (selected || matchAny(g.Owns, e.Path)) {
				s.t.Errorf("%s: a change of %s selects the gate: %t, and changes the key: %t", g.Name, e.Path, selected, again)
			}
		}
		if covered == 0 {
			s.t.Errorf("%s: no file of the sample is an input", g.Name)
		}
	}
}

// proof proves a gate. It returns how often the gate could not run first.
func (s *sample) proof(g Gate) (unknown int) {
	s.t.Helper()
	first := s.prove(s.prover(), g)
	proof := first
	if len(first.Unknown) > 0 {
		unknown++
		if first.Proven() {
			s.t.Errorf("%s: a run that said nothing proves the gate", g.Name)
		}
		proof = s.prove(s.prover(), g)
	}
	if !proof.Proven() || proof.Key != first.Key || proof.Took <= 0 {
		s.t.Errorf("%s: proof = %+v after %+v", g.Name, proof, first)
	}
	if s.setup != "" {
		if proof := s.prove(s.project.prover(), g); proof.Proven() {
			s.t.Errorf("%s: it is proven without the setup command", g.Name)
		}
	}
	return unknown
}

// uselessGate checks that no proof is given to a gate that always gives the
// same answer.
func (s *sample) uselessGate(g Gate) {
	s.t.Helper()
	g.Cmd = "true"
	if proof := s.prove(s.prover(), g); len(proof.Faults) != len(g.Plants) {
		s.t.Errorf("%s: a gate that always passes has the faults %q", g.Name, proof.Faults)
	}
	g.Cmd = "false"
	if proof := s.prove(s.prover(), g); len(proof.Faults) != 1 || !strings.Contains(proof.Faults[0], "unmodified commit") {
		s.t.Errorf("%s: a gate that always fails has the faults %q", g.Name, proof.Faults)
	}
}

// changesBinary applies a plant and tells whether it changes a file with a NUL,
// which is how git knows a binary file.
func (s *sample) changesBinary(g Gate, p Plant) (binary bool) {
	s.t.Helper()
	ctx := context.Background()
	pr := s.prover()
	if err := os.MkdirAll(filepath.Join(pr.Logs, g.Name), 0o700); err != nil {
		s.t.Fatal(err)
	}
	left, err := pr.inCheckout(ctx, g, s.commit, p.Name, func(c Checkout) error {
		var proof Proof
		planted, ok, err := pr.plant(ctx, g, p, c, &proof)
		if err != nil || !ok {
			s.t.Fatalf("%s: %+v, %v", p.Name, proof, err)
		}
		entries, err := s.trunk.Entries(ctx, planted.Commit)
		for _, e := range entries {
			if !slices.Contains(s.entries, e) && strings.Contains(readFile(s.t, path.Join(c.Dir, e.Path)), "\x00") {
				binary = true
			}
		}
		return err
	})
	if err != nil || left != nil {
		s.t.Fatal(err, left)
	}
	return binary
}
