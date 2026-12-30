//go:build unix

package fake

import (
	"os/exec"
	"syscall"
	"time"
)

// ownGroup puts the command in its own process group. The end of its context
// asks the whole group to end, so that git can remove its lock files.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
}

// killGroup kills what is left of the group after the command has ended.
func killGroup(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
