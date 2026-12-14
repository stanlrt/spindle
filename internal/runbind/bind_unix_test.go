//go:build unix

package runbind

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckOwnersDirTightensMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "owners")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkOwnersDir(dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o700 {
		t.Fatalf("mode = %o, want 700", got)
	}
}

func TestCheckOwnersDirRefusesSymlink(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "owners")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	err := checkOwnersDir(link)
	if err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("err = %v, want not-a-directory", err)
	}
}

func TestCheckOwnersDirRefusesFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "owners")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkOwnersDir(file)
	if err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("err = %v, want not-a-directory", err)
	}
}

func TestCheckOwnersDirRefusesOtherUID(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to chown a dir to another uid")
	}
	dir := filepath.Join(t.TempDir(), "owners")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const other = 65534
	if err := os.Chown(dir, other, -1); err != nil {
		t.Skipf("chown to uid %d: %v", other, err)
	}
	err := checkOwnersDir(dir)
	if err == nil || !strings.Contains(err.Error(), "is owned by uid") {
		t.Fatalf("err = %v, want owned-by-uid refusal", err)
	}
}
