//go:build !(linux || darwin || freebsd)

package jobs

// FreeDisk reports ErrDiskUnsupported: this OS has no free-space check, so
// `spindle run` skips it and doctor says so.
func FreeDisk(dir string) (mount string, free uint64, err error) {
	return "", 0, ErrDiskUnsupported
}
