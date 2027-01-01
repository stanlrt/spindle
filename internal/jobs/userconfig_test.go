package jobs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserMinFreeDiskMB(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		path := setUserConfig(t, "")
		mb, set, gotPath, err := UserMinFreeDiskMB()
		if err != nil || set || mb != 0 || gotPath != path {
			t.Fatalf("missing file = (%d, %v, %q, %v), want (0, false, %q, nil)", mb, set, gotPath, err, path)
		}
	})

	t.Run("missing key", func(t *testing.T) {
		path := setUserConfig(t, "[statusline]\nembedded = true\n")
		mb, set, gotPath, err := UserMinFreeDiskMB()
		if err != nil || set || mb != 0 || gotPath != path {
			t.Fatalf("missing key = (%d, %v, %q, %v), want (0, false, %q, nil)", mb, set, gotPath, err, path)
		}
	})

	t.Run("valid value", func(t *testing.T) {
		path := setUserConfig(t, "[machine]\nmin_free_disk_mb = 512\n")
		mb, set, gotPath, err := UserMinFreeDiskMB()
		if err != nil || !set || mb != 512 || gotPath != path {
			t.Fatalf("valid = (%d, %v, %q, %v), want (512, true, %q, nil)", mb, set, gotPath, err, path)
		}
	})

	t.Run("zero and negative rejected", func(t *testing.T) {
		for _, body := range []string{
			"[machine]\nmin_free_disk_mb = 0\n",
			"[machine]\nmin_free_disk_mb = -10\n",
		} {
			setUserConfig(t, body)
			if _, _, _, err := UserMinFreeDiskMB(); err == nil || !strings.Contains(err.Error(), "must be positive") {
				t.Errorf("body %q: err = %v, want positive-value error", body, err)
			}
		}
	})

	t.Run("malformed TOML rejected", func(t *testing.T) {
		path := setUserConfig(t, "[machine\nmin_free_disk_mb = 100\n")
		if _, _, gotPath, err := UserMinFreeDiskMB(); err == nil || gotPath != path {
			t.Fatalf("malformed TOML = (path=%q, err=%v), want error with %q", gotPath, err, path)
		}
	})

	t.Run("falls back to HOME when XDG_CONFIG_HOME unset", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("HOME", home)
		want := filepath.Join(home, ".config", "spindle", "config.toml")
		if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(want, []byte("[machine]\nmin_free_disk_mb = 1024\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mb, set, gotPath, err := UserMinFreeDiskMB()
		if err != nil || !set || mb != 1024 || gotPath != want {
			t.Fatalf("HOME fallback = (%d, %v, %q, %v), want (1024, true, %q, nil)", mb, set, gotPath, err, want)
		}
	})
}
