package state

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const lockFileName = "state.lock"

// Package variables so tests can shorten them.
var (
	lockTimeout = 10 * time.Second
	lockRetry   = 50 * time.Millisecond
)

// pathLocks serializes goroutines of this process per lock path. The kernel
// lock is per open file description, so two goroutines that each open the
// file would not exclude each other.
var pathLocks sync.Map // lock path -> *sync.Mutex

// lock takes the run's lock: an exclusive kernel lock on <run>/state.lock.
// The kernel drops it when the holder dies, so no stale-lock handling exists.
func (s *Store) lock() (func(), error) {
	return acquireLock(filepath.Join(s.Dir, lockFileName))
}

// acquireLock locks path, retrying every lockRetry until lockTimeout passes.
// The file is created once and never removed.
func acquireLock(path string) (func(), error) {
	m, _ := pathLocks.LoadOrStore(path, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		mu.Unlock()
		return nil, fmt.Errorf("state: open lock %s: %w", path, err)
	}
	deadline := time.Now().Add(lockTimeout)
	for {
		ok, err := tryLockFile(f)
		if err != nil {
			f.Close()
			mu.Unlock()
			return nil, fmt.Errorf("state: lock %s: %w", path, err)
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
			return nil, fmt.Errorf("state: lock busy for %s (another spindle process holds %s)", lockTimeout, path)
		}
		time.Sleep(lockRetry)
	}
}
