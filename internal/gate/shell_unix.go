//go:build unix

package gate

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/jobs"
)

const (
	// stopGrace is how long a command may clean up after SIGTERM.
	stopGrace = 2 * time.Second
	// endLimit is how long killed processes may take to go.
	endLimit = 10 * time.Second
	// endPoll is the time between two looks at the processes.
	endPoll = 10 * time.Millisecond
)

// Run is Runner's.
func (Shell) Run(ctx context.Context, c Command) (exit Exit, err error) {
	if err := ctx.Err(); err != nil {
		return Exit{}, err
	}
	log, err := create(c.Log)
	if err != nil {
		return Exit{}, err
	}
	defer log.Close()
	out := log
	if c.Out != "" {
		if out, err = create(c.Out); err != nil {
			return Exit{}, err
		}
		defer out.Close()
	}
	// The name differs for each run, so that a command which runs a Shell itself
	// passes on the variables of both.
	mark := "SPINDLE_RUN_" + rand.Text() + "=1"
	cmd := exec.Command("sh", "-c", c.Line)
	cmd.Dir = c.Dir
	cmd.Env = append(append(gitx.Environ(), c.Env...), mark)
	// The command writes to the files itself. So a child that outlives it holds
	// no pipe that Wait would wait for.
	cmd.Stdout, cmd.Stderr = out, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return Exit{}, fmt.Errorf("start the shell: %w", err)
	}
	cleanupBudget, _ := jobs.ApplyBudget(cmd, jobs.BudgetFromEnv(cmd.Env))
	defer cleanupBudget()
	s := session{leader: cmd.Process.Pid, mark: mark}
	// What the command left behind could change the checkout of the next one.
	defer func() {
		if endErr := s.end(); err == nil && endErr != nil {
			exit, err = Exit{}, endErr
		}
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	limit := time.NewTimer(c.Limit)
	defer limit.Stop()
	select {
	case err = <-done:
	case <-limit.C:
		exit.TimedOut = true
		s.stop(done)
	case <-ctx.Done():
		s.stop(done)
		return Exit{}, ctx.Err()
	}
	var failed *exec.ExitError
	if err != nil && !errors.As(err, &failed) {
		return Exit{}, err
	}
	exit.Code = cmd.ProcessState.ExitCode()
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		exit.Code, exit.Signaled = 128+int(status.Signal()), true
	}
	return exit, nil
}

// create opens a file for output, which may hold private data.
func create(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
}

// session is all that one command started.
type session struct {
	leader int
	// mark is the variable that every process of the command inherits.
	mark string
}

// stop ends the command and waits for its first process.
func (s session) stop(done <-chan error) {
	s.signal(syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(stopGrace):
		s.signal(syscall.SIGKILL)
		<-done
	}
}

// signal reaches the group of the first process even if the others cannot be
// listed, or stop would wait forever.
func (s session) signal(sig syscall.Signal) {
	_ = syscall.Kill(-s.leader, sig)
	pids, _ := s.processes()
	for _, pid := range pids {
		_ = syscall.Kill(pid, sig)
	}
}

// end kills what is left and waits until it is gone. It looks twice, because a
// process shows no variables in the moment in which it starts a program.
func (s session) end() error {
	limit := time.Now().Add(endLimit)
	for gone := 0; ; time.Sleep(endPoll) {
		pids, err := s.processes()
		if err != nil {
			return fmt.Errorf("gate: list the processes of a command: %w", err)
		}
		if len(pids) == 0 {
			if gone++; gone == 2 {
				return nil
			}
			continue
		}
		gone = 0
		if time.Now().After(limit) {
			return fmt.Errorf("gate: the processes %v of a command do not end", pids)
		}
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}
