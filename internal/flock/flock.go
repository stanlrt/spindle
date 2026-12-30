// Package flock is an exclusive kernel file lock with a timeout, shared by
// the packages that serialize read-modify-write cycles across processes.
package flock

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const retry = 50 * time.Millisecond

// pathLocks serializes goroutines of this process per lock path, keyed by the
// absolute cleaned path so two spellings of one file share a gate. The kernel
// lock is per open file description, so two goroutines that each open the
// file would not exclude each other. Each gate is a one-slot channel, so the
// wait for it can time out like the kernel wait.
var pathLocks sync.Map // lock path -> chan struct{}

func gateFor(path string) chan struct{} {
	key := path
	if abs, err := filepath.Abs(path); err == nil {
		key = abs
	}
	g, _ := pathLocks.LoadOrStore(key, make(chan struct{}, 1))
	return g.(chan struct{})
}

// Lock takes an exclusive kernel lock on path, retrying every 50 ms until
// timeout passes. The wait for another goroutine of this process counts
// against the same timeout. The file is created once and never removed. The
// kernel drops the lock when the holder dies, so no stale-lock handling
// exists.
func Lock(path string, timeout time.Duration) (unlock func(), err error) {
	deadline := time.Now().Add(timeout)
	gate := gateFor(path)
	select {
	case gate <- struct{}{}:
	default:
		// The gate is busy: wait for it up to timeout. A zero timeout fails here.
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case gate <- struct{}{}:
		case <-timer.C:
			return nil, fmt.Errorf("flock: lock busy for %s (another goroutine holds %s)", timeout, path)
		}
	}
	release := func() { <-gate }
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		release()
		return nil, fmt.Errorf("flock: open lock %s: %w", path, err)
	}
	for {
		ok, err := tryLockFile(f)
		if err != nil {
			f.Close()
			release()
			return nil, fmt.Errorf("flock: lock %s: %w", path, err)
		}
		if ok {
			return func() {
				unlockFile(f)
				f.Close()
				release()
			}, nil
		}
		if !time.Now().Before(deadline) {
			f.Close()
			release()
			return nil, fmt.Errorf("flock: lock busy for %s (another process holds %s)", timeout, path)
		}
		time.Sleep(retry)
	}
}

// TryLock takes an exclusive kernel lock on path without waiting. ok is
// false when another holder has it (another process, or another goroutine
// of this process). The file is opened close-on-exec, created once and
// never removed; unlock closes it. The kernel drops the lock when the
// holder dies.
func TryLock(path string) (unlock func(), ok bool, err error) {
	gate := gateFor(path)
	select {
	case gate <- struct{}{}:
	default:
		return nil, false, nil
	}
	release := func() { <-gate }
	// os.OpenFile sets O_CLOEXEC, so child processes do not inherit the lock.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		release()
		return nil, false, fmt.Errorf("flock: open lock %s: %w", path, err)
	}
	locked, err := tryLockFile(f)
	if err != nil {
		f.Close()
		release()
		return nil, false, fmt.Errorf("flock: lock %s: %w", path, err)
	}
	if !locked {
		f.Close()
		release()
		return nil, false, nil
	}
	return func() {
		unlockFile(f)
		f.Close()
		release()
	}, true, nil
}
