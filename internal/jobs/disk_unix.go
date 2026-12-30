//go:build linux || darwin || freebsd

package jobs

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// FreeDisk returns the mount point of the file system that holds dir and the
// bytes available on it to an unprivileged user.
func FreeDisk(dir string) (mount string, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return "", 0, fmt.Errorf("statfs %s: %w", dir, err)
	}
	free = uint64(st.Bavail) * uint64(st.Bsize)
	return mountPoint(dir), free, nil
}

// mountPoint walks up from dir while the parent sits on the same device. The
// last directory on dir's device is its mount point. It returns dir itself,
// resolved when it can be, when the walk cannot start.
func mountPoint(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	dir = abs
	dev, ok := device(dir)
	if !ok {
		return dir
	}
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		pdev, ok := device(parent)
		if !ok || pdev != dev {
			return dir
		}
		dir = parent
	}
}

func device(path string) (uint64, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true
}
