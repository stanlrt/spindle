package state

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
)

const lockFileName = "state.lock"

// lockTimeout is a package variable so tests can shorten it.
var lockTimeout = 10 * time.Second

// lock takes the run's lock: an exclusive kernel lock on <run>/state.lock.
// The kernel drops it when the holder dies, so no stale-lock handling exists.
func (s *Store) lock() (func(), error) {
	return acquireLock(filepath.Join(s.Dir, lockFileName))
}

// acquireLock locks path through the shared kernel lock, waiting up to
// lockTimeout. The file is created once and never removed.
func acquireLock(path string) (func(), error) {
	unlock, err := flock.Lock(path, lockTimeout)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return unlock, nil
}
