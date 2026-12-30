package runbind

import (
	"slices"
	"sync"
)

// registryMu guards ownerVars.
var registryMu sync.RWMutex

// ownerVars lists the harness owner variables: each names the pid of the
// harness process that owns the runs started under it. Harness adapters
// register theirs with RegisterOwnerEnv. It starts empty. Guarded by registryMu.
var ownerVars []string

// RegisterOwnerEnv adds harness owner variables: each names the pid of the
// harness process that owns runs started under it. Harness adapters call it
// at init. Empty names and repeats are ignored. Safe for concurrent use.
func RegisterOwnerEnv(names ...string) {
	registryMu.Lock()
	defer registryMu.Unlock()
	for _, n := range names {
		if n != "" && !slices.Contains(ownerVars, n) {
			ownerVars = append(ownerVars, n)
		}
	}
}

// OwnerEnv returns a copy of the registered owner variables, sorted.
func OwnerEnv() []string {
	registryMu.RLock()
	out := slices.Clone(ownerVars)
	registryMu.RUnlock()
	slices.Sort(out)
	return out
}
