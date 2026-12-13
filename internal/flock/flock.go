// Package flock is an exclusive kernel file lock with a timeout, shared by
// the packages that serialize read-modify-write cycles across processes.
package flock

import (
	"fmt"
	"os"
	"sync"
	"time"
)

const retry = 50 * time.Millisecond

// pathLocks serializes goroutines of this process per lock path. The kernel
// lock is per open file description, so two goroutines that each open the
// file would not exclude each other.
var pathLocks sync.Map // lock path -> *sync.Mutex

// Lock takes an exclusive kernel lock on path, retrying every 50 ms until
// timeout passes. The file is created once and never removed. The kernel
// drops the lock when the holder dies, so no stale-lock handling exists.
func Lock(path string, timeout time.Duration) (unlock func(), err error) {
	m, _ := pathLocks.LoadOrStore(path, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		mu.Unlock()
		return nil, fmt.Errorf("flock: open lock %s: %w", path, err)
	}
	deadline := time.Now().Add(timeout)
	for {
		ok, err := tryLockFile(f)
		if err != nil {
			f.Close()
			mu.Unlock()
			return nil, fmt.Errorf("flock: lock %s: %w", path, err)
		}
		if ok {
			return func() {
				unlockFile(f)
				f.Close()
				mu.Unlock()
			}, nil
		}
		if !time.Now().Before(deadline) {
			f.Close()
			mu.Unlock()
			return nil, fmt.Errorf("flock: lock busy for %s (another process holds %s)", timeout, path)
		}
		time.Sleep(retry)
	}
}
