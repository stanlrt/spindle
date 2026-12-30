//go:build linux

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/stanlrt/spindle/internal/termwidth"
)

// openPTY allocates a Linux PTY pair for testing real terminal-width behavior.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("cannot open /dev/ptmx: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	unlock := int32(0)
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, master.Fd(), unix.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		t.Skipf("TIOCSPTLCK: %v", errno)
	}
	var ptn uint32
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, master.Fd(), unix.TIOCGPTN, uintptr(unsafe.Pointer(&ptn))); errno != 0 {
		t.Skipf("TIOCGPTN: %v", errno)
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", ptn), os.O_RDWR, 0)
	if err != nil {
		t.Skipf("open slave pty: %v", err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	return master, slave
}

func (s *site) spindlePTY(cols int, args ...string) string {
	s.t.Helper()
	master, slave := openPTY(s.t)
	cmd := s.command(s.dir, args...)
	cmd.Env = append(cmd.Env, fmt.Sprintf("COLUMNS=%d", cols))
	var errs bytes.Buffer
	cmd.Stdout = slave
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	_ = slave.Close()
	out, _ := io.ReadAll(master)
	if err := cmd.Wait(); err != nil {
		s.t.Fatalf("spindle %s (PTY): %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, out, errs.String())
	}
	return strings.ReplaceAll(string(out), "\r\n", "\n")
}

// Narrow terminal width flows from COLUMNS on a terminal fd through widthOf to
// taskstatus.Input.Width for both `spindle status` and `spindle status <id>`.
func TestStatusNarrowTerminalWidth(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	dir := s.draft("narrow-task")
	put(t, s.dir+"/"+dir+"/task.toml",
		"title = \"A very long task title that easily exceeds forty-four columns when displayed\"\n"+
			"touches = [\"narrow.txt\"]\n\n[[accept]]\nrule = \"it works\"\ncheck = \"test -f narrow.txt\"\ndeliverable = true\n")
	s.spindle("task", "add", dir)

	for _, args := range [][]string{{"status"}, {"status", "narrow-task"}} {
		out := s.spindlePTY(44, args...)
		if !strings.Contains(out, "narrow-task") {
			t.Fatalf("status %v on narrow PTY missing task:\n%s", args, out)
		}
		for line := range strings.Lines(out) {
			line = strings.TrimSuffix(line, "\n")
			// Commands/paths are allowed to stay intact; prose and titles must fit in 44 cells.
			if strings.HasPrefix(strings.TrimSpace(line), "spindle ") {
				continue
			}
			if w := termwidth.Width(line); w > 44 {
				t.Errorf("spindle %v with COLUMNS=44 produced %d-cell line: %q", args, w, line)
			}
		}
	}
}
