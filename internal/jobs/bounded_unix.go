//go:build unix

package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// boundedGrace is how long RunBounded waits after SIGTERM before it sends
// SIGKILL. It also bounds how long Wait keeps reading stdout after the
// command exits, so a background child that holds the pipe cannot hang it.
const boundedGrace = 200 * time.Millisecond

// RunBounded runs argv in its own process group, with env appended to the
// process environment and stdin fed from stdin. It returns stdout (stderr is
// discarded). When timeout passes or ctx ends, it sends SIGTERM to the
// recorded group, then SIGKILL after 200 ms, and returns what the command
// printed so far with a non-nil error. If Wait has not returned 400 ms
// after SIGKILL (the signal failed, for example with EPERM), it returns nil
// output with that error and leaves the command to the OS. A command that
// exits 0 while a child keeps stdout open past the 200 ms grace returns its
// output with exec.ErrWaitDelay.
func RunBounded(ctx context.Context, argv, env []string, stdin []byte, timeout time.Duration) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("jobs: bounded run needs a command")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	ownGroup(cmd)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.WaitDelay = boundedGrace
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("jobs: start %s: %w", argv[0], err)
	}
	pgid := cmd.Process.Pid
	start := procStart(pgid)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var cause error
	select {
	case err := <-done:
		return out.Bytes(), err
	case <-timer.C:
		cause = fmt.Errorf("jobs: %s timed out after %s", argv[0], timeout)
	case <-ctx.Done():
		cause = ctx.Err()
	}

	// signal reaches the group only while its leader is still the process
	// that was started: once it is reaped its pid may belong to someone else.
	signal := func(sig syscall.Signal) {
		if start != "" && procStart(pgid) == start {
			_ = signalGroup(pgid, sig)
		}
	}
	signal(syscall.SIGTERM)
	grace := time.NewTimer(boundedGrace)
	defer grace.Stop()
	select {
	case <-done:
	case <-grace.C:
		signal(syscall.SIGKILL)
		kill := time.NewTimer(2 * boundedGrace) // longer than WaitDelay
		defer kill.Stop()
		select {
		case <-done:
		case <-kill.C:
			// Wait may still copy into out: do not read it.
			return nil, cause
		}
	}
	return out.Bytes(), cause
}
