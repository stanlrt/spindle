//go:build unix

package engine

import "syscall"

// markTestFdsCloseOnExec marks descriptors 3..255 close-on-exec.
func markTestFdsCloseOnExec() {
	for fd := 3; fd < 256; fd++ {
		syscall.CloseOnExec(fd)
	}
}
