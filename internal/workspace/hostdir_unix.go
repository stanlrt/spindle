//go:build unix

package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// tmpRoot is the directory holding the host state dir; tests override it.
var tmpRoot = "/tmp"

// HostDir returns the host-wide spindle state dir, creating it with mode
// 0700: /tmp/spindle-<uid> on unix, %LOCALAPPDATA%\spindle on Windows.
func HostDir() (string, error) {
	dir := filepath.Join(tmpRoot, fmt.Sprintf("spindle-%d", os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("workspace: create %s: %w", dir, err)
	}
	if err := checkPrivate(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// checkPrivate fails unless dir is a real directory (not a symlink) owned by
// the current user with no group or other permission bits.
func checkPrivate(dir string) error {
	uid := os.Getuid()
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("workspace: stat %s: %w", dir, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || int(st.Uid) != uid || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("workspace: %s is not a private directory owned by uid %d", dir, uid)
	}
	return nil
}
