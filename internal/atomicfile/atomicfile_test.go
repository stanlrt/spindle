package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteReplacesAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{"one", "two"} {
		if err := Write(dir, "f.txt", []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "f.txt")
	if b, err := os.ReadFile(path); err != nil || string(b) != "two" {
		t.Errorf("content = %q, %v; want two", b, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("stat = %v, %v; want mode 0600", fi, err)
	}
	wantOnly(t, dir, "f.txt")
}

func TestWriteFailureKeepsTargetAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	// A folder with content cannot be replaced by a file.
	if err := os.MkdirAll(filepath.Join(dir, "target", "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := Write(dir, "target", []byte("x"), 0o644)
	if err == nil || !strings.HasPrefix(err.Error(), "write target: ") {
		t.Errorf("err = %v, want one that starts with \"write target: \"", err)
	}
	wantOnly(t, dir, "target")
}

func TestWriteMissingFolder(t *testing.T) {
	err := Write(filepath.Join(t.TempDir(), "none"), "f", nil, 0o644)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist in its chain", err)
	}
}

func wantOnly(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		t.Errorf("folder holds %v, want only %s", entries, name)
	}
}
