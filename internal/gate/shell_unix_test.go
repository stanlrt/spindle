//go:build unix

package gate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func shell(t *testing.T, ctx context.Context, line string, limit time.Duration) (exit Exit, dir string, err error) {
	t.Helper()
	dir = t.TempDir()
	exit, err = Shell{}.Run(ctx, Command{Line: line, Dir: dir, Env: []string{"EXTRA=more"}, Limit: limit, Log: filepath.Join(dir, "log")})
	return exit, dir, err
}

func TestShellExit(t *testing.T) {
	for _, tc := range []struct {
		line, log string
		want      Exit
	}{
		{"true", "", Exit{}},
		{"echo out; echo err >&2; exit 3", "out\nerr\n", Exit{Code: 3}},
		{`echo "$EXTRA"; exit 75`, "more\n", Exit{Code: 75}},
		{"kill -9 $$", "", Exit{Code: 137, Signaled: true}},
		{"exit 137", "", Exit{Code: 137}},
		{"cat", "", Exit{}}, // there is no input to wait for
		{"no-such-command 2>/dev/null", "", Exit{Code: 127}},
	} {
		exit, dir, err := shell(t, context.Background(), tc.line, time.Minute)
		if err != nil || exit != tc.want {
			t.Errorf("%q: exit = %+v, %v; want %+v", tc.line, exit, err, tc.want)
		}
		if got := readFile(t, filepath.Join(dir, "log")); got != tc.log {
			t.Errorf("%q: log = %q, want %q", tc.line, got, tc.log)
		}
	}
	_, err := Shell{}.Run(context.Background(), Command{Line: "true", Dir: filepath.Join(t.TempDir(), "gone"), Limit: time.Minute, Log: filepath.Join(t.TempDir(), "log")})
	if err == nil {
		t.Error("a command without its folder ran")
	}
}

func TestShellSplitsTheOutput(t *testing.T) {
	dir := t.TempDir()
	log, out := filepath.Join(dir, "log"), filepath.Join(dir, "out")
	exit, err := Shell{}.Run(context.Background(), Command{Line: "echo out; echo err >&2", Dir: dir, Limit: time.Minute, Log: log, Out: out})
	if err != nil || exit != (Exit{}) || readFile(t, log) != "err\n" || readFile(t, out) != "out\n" {
		t.Errorf("exit = %+v, %v; log = %q, out = %q", exit, err, readFile(t, log), readFile(t, out))
	}
}

// wantGone checks that the process whose id is in the file has ended.
func wantGone(t *testing.T, file string) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, file)))
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err != nil || !strings.Contains(string(stat), ") Z ") {
			t.Errorf("process %d still runs", pid)
		}
	}
}

func TestShellEndsAtItsLimit(t *testing.T) {
	// Neither process ends by itself or on SIGTERM.
	start := time.Now()
	exit, dir, err := shell(t, context.Background(), `trap "" TERM; (trap "" TERM; sleep 600) & echo $! > child; while :; do sleep 1; done`, 300*time.Millisecond)
	if err != nil || !exit.TimedOut {
		t.Errorf("exit = %+v, %v; want a time out", exit, err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("it took %s to end the command", took)
	}
	wantGone(t, filepath.Join(dir, "child"))
}

func TestShellLeavesNoChild(t *testing.T) {
	exit, dir, err := shell(t, context.Background(), "sleep 600 & echo $! > child", time.Minute)
	if err != nil || exit != (Exit{}) {
		t.Errorf("exit = %+v, %v; want success", exit, err)
	}
	wantGone(t, filepath.Join(dir, "child"))
}

func TestShellStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	_, dir, err := shell(t, ctx, "echo $$ > child; exec sleep 600", time.Minute)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want that of the context", err)
	}
	wantGone(t, filepath.Join(dir, "child"))
	if _, _, err := shell(t, ctx, "touch ran", time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v for a context that has ended", err)
	}
}
