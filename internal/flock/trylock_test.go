package flock

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestTryLockInProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	unlock, ok, err := TryLock(path)
	if err != nil || !ok {
		t.Fatalf("first TryLock = ok %v, err %v, want ok", ok, err)
	}
	_, ok2, err := TryLock(path)
	if err != nil || ok2 {
		t.Fatalf("second TryLock = ok %v, err %v, want busy without error", ok2, err)
	}
	unlock()
	unlock2, ok3, err := TryLock(path)
	if err != nil || !ok3 {
		t.Fatalf("TryLock after unlock = ok %v, err %v, want ok", ok3, err)
	}
	unlock2()
}

func TestTryLockAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), holdEnv+"="+path, holdEnv+"_READY="+filepath.Join(dir, "ready"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		unlock, ok, err := TryLock(path)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		unlock() // helper has not taken it yet
		if time.Now().After(deadline) {
			t.Fatalf("helper pid %d never held the lock", cmd.Process.Pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	cmd.Process.Kill()
	cmd.Wait()
	unlock, ok, err := TryLock(path)
	if err != nil || !ok {
		t.Fatalf("TryLock after holder died = ok %v, err %v, want ok", ok, err)
	}
	unlock()
}
