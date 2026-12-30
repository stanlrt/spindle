package gate

import (
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/trunk"
)

// fullTOML is a gate that uses every key.
const fullTOML = `
rule     = "Core packages never reach the old engine"
source   = "design decision, 2026-12-27"
owner    = "maintainer"
cmd      = "scripts/import-check"
inputs   = ["src/**", "deps.txt"]
owns     = ["scripts/import-check"]
versions = "scripts/import-check --version"
env      = ["CHECK_LEVEL"]
budget   = "90s"
when     = "land"
blocks   = "yes"
`

// shortTOML has only the required keys.
const shortTOML = "rule = \"R\"\nsource = \"S\"\nowner = \"O\"\ncmd = \"true\"\ninputs = [\"src/**\"]\n"

// folder is a gate folder with a plant. more holds further files by their path
// in the folder; a name with a "*" at the end is executable.
func folder(name, toml string, more map[string]string) Folder {
	f := Folder{Name: name, Files: []trunk.File{
		{Path: Dir + "/" + name + "/gate.toml", Data: []byte(toml)},
		{Path: Dir + "/" + name + "/plants/p.patch", Data: []byte("patch")},
	}}
	for file, data := range more {
		file, exec := strings.CutSuffix(file, "*")
		f.Files = append(f.Files, trunk.File{Path: Dir + "/" + name + "/" + file, Data: []byte(data), Exec: exec})
	}
	return f
}

func parse(t *testing.T, f Folder) Gate {
	t.Helper()
	g, problems := Parse(f)
	wantProblems(t, problems)
	return g
}

// wantProblems checks that each problem holds the wanted text, in order, and
// that each one names a file, a key, a rule and a way out.
func wantProblems(t *testing.T, got []Problem, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d problems %q, want %d %q", len(got), got, len(want), want)
	}
	for i, p := range got {
		if p.File == "" || p.Key == "" || p.Rule == "" || p.Fix == "" {
			t.Errorf("problem %#v leaves a field empty", p)
		}
		if !strings.Contains(p.Error(), want[i]) {
			t.Errorf("problem %q lacks %q", p.Error(), want[i])
		}
	}
}
