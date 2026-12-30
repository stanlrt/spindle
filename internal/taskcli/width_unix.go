//go:build linux || darwin

package taskcli

import (
	"os"

	"golang.org/x/sys/unix"
)

// cells is the width of the terminal behind f, or 0.
func cells(f *os.File) int {
	size, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0
	}
	return int(size.Col)
}
