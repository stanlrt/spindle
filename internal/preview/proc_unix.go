//go:build unix

package preview

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcessGroup(cmd *exec.Cmd, waitDone <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	// Try graceful SIGTERM to the entire process group first (allow up to 2s so
	// transports like tailscale funnel can cleanly tear down state).
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	if waitDone != nil {
		select {
		case <-waitDone:
			return
		case <-time.After(2 * time.Second):
		}
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		_ = cmd.Process.Kill()
	}
	if waitDone != nil {
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
		}
	}
}

func shellCommand(script string) *exec.Cmd {
	return exec.Command("sh", "-c", script)
}
