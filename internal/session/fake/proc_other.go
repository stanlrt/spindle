//go:build !unix

package fake

import (
	"os/exec"
	"time"
)

// ownGroup only bounds the wait: without process groups, the end of the
// context kills the command itself.
func ownGroup(cmd *exec.Cmd) { cmd.WaitDelay = 2 * time.Second }

func killGroup(*exec.Cmd) {}
