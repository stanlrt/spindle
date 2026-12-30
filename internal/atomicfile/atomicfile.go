// Package atomicfile replaces a file so that a reader sees the old content or
// the new content, never a part of one.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// TempMark is in the name of the temp files Write leaves while it writes;
// readers skip them.
const TempMark = ".tmp-"

// Write writes data to dir/name through a temp file in the same directory and
// a rename. The temp file gets perm before any data is written, so the content
// is never wider than perm. On Windows the rename is retried 3 times at 20 ms
// before the error is returned, because a reader may hold the file open.
// Errors start with "write <name>: "; callers add their own prefix.
func Write(dir, name string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(dir, name+TempMark+"*")
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := tmp.Chmod(perm); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := renameReplace(tmpName, filepath.Join(dir, name)); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", name, err)
	}
	// Best effort: persist the rename. Directories cannot be synced on every platform.
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// renameReplace renames from over to. Windows can refuse the rename while a
// reader has the target open, so it retries before it gives up.
func renameReplace(from, to string) error {
	err := os.Rename(from, to)
	if runtime.GOOS != "windows" {
		return err
	}
	for i := 0; i < 3 && err != nil; i++ {
		time.Sleep(20 * time.Millisecond)
		err = os.Rename(from, to)
	}
	return err
}
