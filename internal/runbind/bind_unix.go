//go:build unix

package runbind

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// checkOwnersDir refuses a bind dir that is not a real directory of the
// current user, and tightens group and other permission bits to 0700.
// The checks and the chmod all go through one open fd, and O_NOFOLLOW
// refuses a symlink at the last path element, so the dir cannot be
// swapped for a link between the check and the chmod.
func checkOwnersDir(dir string) error {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		// A symlink gives ELOOP and a non-directory gives ENOTDIR.
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
			return fmt.Errorf("runbind: %s is not a directory", dir)
		}
		var pe *os.PathError
		if errors.As(err, &pe) {
			pe.Op = "open" // the failing call is open, not lstat
		}
		return fmt.Errorf("runbind: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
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
		if err := f.Chmod(0o700); err != nil {
			return fmt.Errorf("runbind: %w", err)
		}
	}
	return nil
}
