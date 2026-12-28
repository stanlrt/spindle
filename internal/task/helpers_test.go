package task

import (
	"strings"
	"testing"
)

const (
	blobA = "0123456789abcdef0123456789abcdef01234567"
	blobB = "89abcdef0123456789abcdef0123456789abcdef"
)

// openFolder is a folder on trunk with a settled spec.
func openFolder(id, toml string) Folder {
	return Folder{Dir: "docs/spindle/tasks/" + id, TOML: []byte(toml), HasSpec: true, Spec: []byte("# Spec\n\nText.\n")}
}

// stubFolder is a folder on trunk without a spec.
func stubFolder(id, toml string) Folder {
	return Folder{Dir: "docs/spindle/tasks/" + id, TOML: []byte(toml)}
}

const acceptOne = "\n[[accept]]\nrule = \"r\"\ncheck = \"c\"\ndeliverable = true\n"

// valid is an open task with the given needs and touches, written as TOML list items.
func valid(id, needs, touches string) Folder {
	return openFolder(id, "title = \"T\"\nneeds = ["+needs+"]\ntouches = ["+touches+"]\n"+acceptOne)
}

func closedAs(id string, o Outcome) ClosedFile {
	return ClosedFile{ID: id, Data: []byte("2027-01-08\t" + id + "\t" + string(o) + "\t" + blobA + "\t" + blobB + "\tTitle\n")}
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
