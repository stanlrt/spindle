//go:build !unix

package preview

import (
	"os/exec"
	"runtime"
	"strconv"
	"time"
)

func configureProcessGroup(_ *exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd, waitDone <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		pid := strconv.Itoa(cmd.Process.Pid)
		// Attempt graceful process-tree termination before forcing teardown so
		// grandchild tunnel processes do not leak.
		_ = exec.Command("taskkill", "/T", "/PID", pid).Run()
		if waitDone != nil {
			select {
			case <-waitDone:
				return
			case <-time.After(1 * time.Second):
			}
		}
		if err := exec.Command("taskkill", "/F", "/T", "/PID", pid).Run(); err != nil {
			_ = cmd.Process.Kill()
		}
	} else {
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
	if runtime.GOOS == "windows" {
		return exec.Command("cmd", "/c", script)
	}
	return exec.Command("sh", "-c", script)
}
