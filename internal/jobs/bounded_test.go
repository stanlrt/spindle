//go:build unix

package jobs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBoundedPassesStdinAndEnv(t *testing.T) {
	out, err := RunBounded(context.Background(),
		[]string{"/bin/sh", "-c", `cat; printf ' %s' "$BOUNDED_TEST"`}, []string{"BOUNDED_TEST=1"}, []byte("hello"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "hello 1" {
		t.Fatalf("out = %q", out)
	}
}

func TestBoundedTimeoutKillsGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	script := `sleep 20 & echo $! > ` + pidFile + `; printf partial; wait`
	start := time.Now()
	out, err := RunBounded(context.Background(), []string{"/bin/sh", "-c", script}, nil, nil, 500*time.Millisecond)
	b, rerr := os.ReadFile(pidFile)
	pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
	if rerr != nil || perr != nil || pid <= 1 {
		t.Fatalf("grandchild pid not recorded: %q (%v, %v)", b, rerr, perr)
	}
	p := adopt(t, pid) // registered at once: TestMain kills it by pid and start token if it leaks
	if err == nil || string(out) != "partial" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout not enforced")
	}
	if !waitUntil(2*time.Second, func() bool { return !p.alive() }) {
		t.Fatalf("grandchild %d survived the group kill", pid)
	}
}

func TestBoundedStartFailureSignalsNothing(t *testing.T) {
	_, err := RunBounded(context.Background(), []string{"/nonexistent/binary"}, nil, nil, time.Second)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "jobs: start /nonexistent/binary") {
		t.Fatalf("start error not wrapped: %v", err)
	}
}
