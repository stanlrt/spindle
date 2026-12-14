//go:build unix

package runbind

import (
	"fmt"
	"os"
	"syscall"
)

// checkOwnersDir refuses a bind dir that is not a real directory of the
// current user, and tightens group and other permission bits to 0700.
func checkOwnersDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("runbind: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("runbind: %s is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("runbind: %s is owned by uid %d", dir, st.Uid)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("runbind: %w", err)
		}
	}
	return nil
}
