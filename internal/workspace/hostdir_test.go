package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestHostDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", t.TempDir())
	} else {
		old := tmpRoot
		tmpRoot = t.TempDir()
		t.Cleanup(func() { tmpRoot = old })
	}
	dir, err := HostDir()
	if err != nil {
		t.Fatalf("HostDir: %v", err)
	}
	if runtime.GOOS != "windows" {
		if want := fmt.Sprintf("spindle-%d", os.Getuid()); !strings.HasSuffix(dir, want) {
			t.Errorf("dir %q does not end with %q", dir, want)
		}
		fi, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("mode = %o, want 700", fi.Mode().Perm())
		}
		// An existing private dir is accepted.
		if _, err := HostDir(); err != nil {
			t.Errorf("second HostDir: %v", err)
		}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Errorf("dir %q missing: %v", dir, err)
	}
}

func TestHostDirRefusesUnsafe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix ownership checks")
	}
	old := tmpRoot
	t.Cleanup(func() { tmpRoot = old })

	t.Run("open mode", func(t *testing.T) {
		tmpRoot = t.TempDir()
		dir := filepath.Join(tmpRoot, fmt.Sprintf("spindle-%d", os.Getuid()))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := HostDir()
		if err == nil || !strings.Contains(err.Error(), "is not a private directory owned by uid") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		tmpRoot = t.TempDir()
		target := t.TempDir()
		dir := filepath.Join(tmpRoot, fmt.Sprintf("spindle-%d", os.Getuid()))
		if err := os.Symlink(target, dir); err != nil {
			t.Fatal(err)
		}
		_, err := HostDir()
		if err == nil || !strings.Contains(err.Error(), "is not a private directory owned by uid") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestHostDirWindowsNeedsLocalAppData(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	t.Setenv("LOCALAPPDATA", "")
	if _, err := HostDir(); err == nil || err.Error() != "workspace: LOCALAPPDATA is not set" {
		t.Fatalf("err = %v", err)
	}
}
