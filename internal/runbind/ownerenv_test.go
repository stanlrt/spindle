package runbind

import (
	"slices"
	"sync"
	"testing"
)

func TestRegisterOwnerEnvIgnoresEmptyAndRepeats(t *testing.T) {
	t.Cleanup(func() {
		registryMu.Lock()
		ownerVars = nil
		registryMu.Unlock()
	})
	RegisterOwnerEnv("", "B_PID", "A_PID", "A_PID")
	if got := OwnerEnv(); !slices.Equal(got, []string{"A_PID", "B_PID"}) {
		t.Errorf("OwnerEnv() = %v, want [A_PID B_PID]", got)
	}
}

func TestOwnerEnvConcurrent(t *testing.T) {
	t.Cleanup(func() {
		registryMu.Lock()
		ownerVars = nil
		registryMu.Unlock()
	})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				RegisterOwnerEnv("C_PID")
				_ = OwnerEnv()
			}
		}()
	}
	wg.Wait()
	if got := OwnerEnv(); !slices.Equal(got, []string{"C_PID"}) {
		t.Errorf("OwnerEnv() = %v, want [C_PID]", got)
	}
}
