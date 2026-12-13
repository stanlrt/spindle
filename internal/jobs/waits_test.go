//go:build unix

package jobs

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const probeLocks = "1: FLOCK  ADVISORY  WRITE 1222384 08:01:172004 0 EOF\n" +
	"1: -> FLOCK  ADVISORY  WRITE 1222386 08:01:172004 0 EOF\n" +
	"2: POSIX  ADVISORY  READ 99 00:1f:55 0 EOF\n" +
	"garbage line\n"

func TestParseLocks(t *testing.T) {
	got := parseLocks(probeLocks)
	want := []lockEntry{
		{Blocked: false, Type: "FLOCK", PID: 1222384, Dev: "08:01", Ino: 172004},
		{Blocked: true, Type: "FLOCK", PID: 1222386, Dev: "08:01", Ino: 172004},
		{Blocked: false, Type: "POSIX", PID: 99, Dev: "00:1f", Ino: 55},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestFdinfoIno(t *testing.T) {
	ino, ok := fdinfoIno("pos:\t0\nflags:\t0100000\nmnt_id:\t30\nino:\t172004\nlock:\t1: FLOCK ...\n")
	if !ok || ino != 172004 {
		t.Fatalf("ino = %d, %v", ino, ok)
	}
}

func fakeView() procView {
	comm := map[int]string{1222384: "flock", 1222386: "flock", 7: "sleep"}
	wchan := map[int]string{7: "hrtimer_nanosleep", 8: "0"}
	return procView{
		Comm:      func(p int) string { return comm[p] },
		Wchan:     func(p int) string { return wchan[p] },
		LockPath:  func(int, uint64) string { return "/tmp/go-heavy.lock" },
		Alive:     func(p int) bool { return p != 1222384 || !holderGone },
		FDHolders: func(uint64) []int { return []int{4242} },
	}
}

var holderGone bool

func TestDescribeWaitsGoneHolder(t *testing.T) {
	holderGone = true
	t.Cleanup(func() { holderGone = false })
	in := map[int]bool{1222386: true}
	got := describeWaits(parseLocks(probeLocks), in, []int{1222386}, fakeView())
	want := "pid 1222386 (flock) waits for flock lock on /tmp/go-heavy.lock held by pid 1222384 (gone), lock still open in pid 4242 (), outside this job"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestDescribeWaitsSelfHeldLock(t *testing.T) {
	in := map[int]bool{1222384: true, 1222386: true}
	got := describeWaits(parseLocks(probeLocks), in, []int{1222386}, fakeView())
	want := "pid 1222386 (flock) waits for flock lock on /tmp/go-heavy.lock held by pid 1222384 (flock), inside this job"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestDescribeWaitsOutsideHolder(t *testing.T) {
	got := describeWaits(parseLocks(probeLocks), map[int]bool{1222386: true}, []int{1222386}, fakeView())
	if !strings.HasSuffix(got, "held by pid 1222384 (flock), outside this job") {
		t.Fatalf("got %q", got)
	}
}

func TestDescribeWaitsWchanLeaves(t *testing.T) {
	got := describeWaits(nil, map[int]bool{7: true, 8: true}, []int{8, 7}, fakeView())
	want := "pid 7 (sleep) waits in hrtimer_nanosleep; pid 8 () is running"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestWaitsOnRealFlock: this test process holds a flock on a temp file and a
// child flock(1) blocks on it, so the holder is inside the pid set.
func TestWaitsOnRealFlock(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	bin, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("flock(1) not installed")
	}
	path := filepath.Join(t.TempDir(), "held.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(bin, path, "true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	if pid <= 1 {
		t.Fatalf("bad child pid %d", pid)
	}
	adopt(t, pid) // recorded with its start token; TestMain's survivor check sees it
	t.Cleanup(func() { child.Process.Kill(); child.Wait() })
	self := os.Getpid()
	var got string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got = WaitsOn([]int{self, pid}); strings.Contains(got, "held by") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	want := "pid " + strconv.Itoa(pid) + " (flock) waits for flock lock on " + path +
		" held by pid " + strconv.Itoa(self)
	if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "inside this job") {
		t.Fatalf("got  %q\nwant prefix %q", got, want)
	}
}

func TestTreeCPUTicksSelf(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	if _, ok := treeCPUTicks([]int{os.Getpid(), 1 << 30}); !ok {
		t.Fatal("treeCPUTicks not ok on linux")
	}
}

func TestFdinfoHasLock(t *testing.T) {
	if !fdinfoHasLock("pos:\t0\nflags:\t02\nmnt_id:\t29\nino:\t55\nlock:\t1: FLOCK  ADVISORY  WRITE 9 00:1f:55 0 EOF\n") {
		t.Error("lock line not found")
	}
	if fdinfoHasLock("pos:\t0\nflags:\t02\nino:\t55\n") || fdinfoHasLock("") {
		t.Error("lock reported without a lock line")
	}
}
