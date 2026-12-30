//go:build unix

package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTimeoutKillsGrandchildProcessGroup(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")

	script := "#!/bin/sh\nsleep 30 &\necho $! > " + pidFile + "\nwait\n"
	dir := writeTempPlugin(t, root, "grandchild-hang", `
name = "grandchild-hang"
version = "0.1.0"
api_version = 1
description = "Spawns a grandchild that hangs"
matches = ["**"]

[commands]
affected = "bin/affected"
`, map[string]string{"bin/affected": script})

	p, problems, err := Load(dir)
	if err != nil || len(problems) > 0 {
		t.Fatalf("Load failed: err=%v problems=%v", err, problems)
	}

	runner := Runner{Timeout: 250 * time.Millisecond}
	start := time.Now()
	res := runner.Affected(ctx, []Plugin{p}, AffectedRequest{
		RepoRoot:     t.TempDir(),
		ChangedPaths: []string{"a.txt"},
	})
	elapsed := time.Since(start)

	if !res.FullFallback || len(res.Warnings) != 1 || res.Warnings[0].Kind != WarningTimeout {
		t.Fatalf("expected FullFallback + WarningTimeout, got %+v", res)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("timeout took %s, expected prompt process-group kill without waiting on grandchild", elapsed)
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("expected grandchild pidfile to be written: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatalf("parse grandchild pid %q: %v", string(rawPID), err)
	}

	// Verify the grandchild process is dead (give the OS brief time to reap).
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("grandchild pid %d survived process-group kill", pid)
}
