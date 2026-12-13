//go:build unix

package admit

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
)

// TestRusageScope documents what ru_maxrss reports for a parent that forks two
// ~100 MB children at once.
func TestRusageScope(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux rusage semantics")
	}
	single := helperMaxrssKB(t, "child")
	tree := helperMaxrssKB(t, "parent")
	t.Logf("one child: %d MB; parent with two concurrent children: %d MB", single/1024, tree/1024)
	if tree < single*9/10 {
		t.Fatalf("tree peak %d KB below a single child %d KB", tree, single)
	}
	if tree >= single*18/10 {
		t.Logf("ru_maxrss of a wait covers the whole tree as a sum")
	} else {
		t.Logf("ru_maxrss is the largest single process, not the tree sum; jobs records the max of its tree sample and ru_maxrss")
	}
}

// helperMaxrssKB runs the test binary as the named helper and returns the
// ru_maxrss its wait reports. The helper's PID is recorded and checked.
func helperMaxrssKB(t *testing.T, role string) int64 {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "ADMIT_HELPER="+role)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	waited := false
	t.Cleanup(func() {
		if !waited {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			_ = cmd.Wait()
		}
		if err := syscall.Kill(pid, 0); err == nil {
			t.Errorf("pid %d still alive", pid)
		}
	})
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	waited = true
	return cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss
}
