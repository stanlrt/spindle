//go:build unix

package dispatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// childGrace is how long a group may take to end by itself. Git removes its lock
// files then.
const childGrace = 5 * time.Second

// shell is the command line that runs a command of .spindle.toml.
func shell(command string) []string { return []string{"sh", "-c", command} }

// runChild runs a command that must not go on beside a later one, also when
// this process is killed meanwhile. A small wrapper shell leads a process
// group of its own, holds the lock on the file at lock (fd 3), writes its
// group number there, and runs the command with fd 3 closed so that a daemon
// leaving the process group never inherits the lock. While the lock is held,
// the wrapper process itself lives, so the group number cannot have been
// reused. Whoever finds the lock held ends the group first.
//
// started gets the group. The error of a command that failed is an
// *exec.ExitError.
func runChild(ctx context.Context, lock, dir string, out *os.File, args []string, started func(group int)) error {
	f, err := lockChild(ctx, lock)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(0); err != nil {
		return err
	}
	// Trap SIGTERM to a no-op in the wrapper so it stays alive holding fd 3
	// until the child finishes cleaning up (children reset trapped signals to
	// SIG_DFL across exec). Close fd 3 for the child so setsid daemons do not
	// inherit the lock.
	cmd := exec.Command("sh", append([]string{"-c", `trap ':' TERM; printf '%d\n' "$$" >&3 && "$@" 3>&-`, "sh"}, args...)...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, out, out
	cmd.ExtraFiles = []*os.File{f} // descriptor 3
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	group := cmd.Process.Pid
	started(group)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		err = cmd.Wait()
	}()
	select {
	case <-ended:
		return err
	case <-ctx.Done():
	}
	_ = syscall.Kill(-group, syscall.SIGTERM)
	select {
	case <-ended:
	case <-time.After(childGrace):
	}
	_ = syscall.Kill(-group, syscall.SIGKILL)
	<-ended
	return context.Cause(ctx)
}

// endChild ends the group of a command that an earlier process left behind.
func endChild(ctx context.Context, lock string) error {
	if !exists(lock) {
		return nil
	}
	f, err := lockChild(ctx, lock)
	if err != nil {
		return err
	}
	return errors.Join(os.Remove(lock), f.Close())
}

// lockChild takes the lock, and ends the group that holds it.
func lockChild(ctx context.Context, lock string) (*os.File, error) {
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	group, signal := 0, syscall.SIGTERM
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		waited := time.Since(start)
		switch {
		case err == nil:
			return f, nil
		case errors.Is(err, syscall.EINTR):
			continue
		case !errors.Is(err, syscall.EWOULDBLOCK):
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		case waited > 2*childGrace:
			err = fmt.Errorf("the process group %d of an earlier command does not end", group)
		default:
			if waited > childGrace {
				signal = syscall.SIGKILL
			}
			// The command writes the number first of all, but maybe not yet.
			if group = readGroup(f); group > 1 {
				_ = syscall.Kill(-group, signal)
			}
			continue
		}
		f.Close()
		return nil, err
	}
}

func readGroup(f *os.File) int {
	data, _ := io.ReadAll(io.NewSectionReader(f, 0, 32))
	text, whole := strings.CutSuffix(string(data), "\n")
	n, err := strconv.Atoi(text)
	if err != nil || !whole {
		return 0
	}
	return n
}
