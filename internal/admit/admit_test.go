package admit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
)

const (
	gb = int64(1024 * 1024) // KB per GB
)

// Helper processes for the ru_maxrss scope check. The test binary re-executes
// itself with ADMIT_HELPER set.
func TestMain(m *testing.M) {
	switch os.Getenv("ADMIT_HELPER") {
	case "child":
		buf := make([]byte, 100<<20)
		for i := 0; i < len(buf); i += 4096 {
			buf[i] = 1
		}
		time.Sleep(300 * time.Millisecond)
		_ = buf[len(buf)-1]
		os.Exit(0)
	case "parent":
		var cmds []*exec.Cmd
		for i := 0; i < 2; i++ {
			c := exec.Command(os.Args[0])
			c.Env = append(os.Environ(), "ADMIT_HELPER=child")
			if err := c.Start(); err != nil {
				os.Exit(2)
			}
			cmds = append(cmds, c)
		}
		for _, c := range cmds {
			_ = c.Wait()
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func gbs(n float64) int64 { return int64(n * float64(gb)) }

func okSample() Sample {
	return Sample{Cores: 4, Load1: 0.5, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb, CPUPressure10: 1, MemPressure10: 0}
}

func lim() Limits { return Limits{Floor: gb, MaxCPUPressure: 40} }

func TestDecide(t *testing.T) {
	cost := &Cost{PeakRSSKB: gb, CPUSeconds: 4, WallSeconds: 2} // need 2 cores
	recent := func(kb int64, cores float64) Running {
		return Running{ReservedKB: kb, CoresNeeded: cores, Admitted: time.Now().Add(-5 * time.Second)}
	}
	old := func(kb int64, cores float64) Running {
		return Running{ReservedKB: kb, CoresNeeded: cores, Admitted: time.Now().Add(-5 * time.Minute)}
	}
	unknownAll := Sample{Cores: 4, Load1: -1, MemTotalKB: -1, MemAvailableKB: -1, CPUPressure10: -1, MemPressure10: -1}
	tests := []struct {
		name   string
		s      Sample
		c      *Cost
		run    []Running
		wantOK bool
		reason string // substring when denied
	}{
		{"unknown cost alone", okSample(), nil, nil, true, ""},
		{"unknown cost not alone", okSample(), nil, []Running{old(0, 1)}, false, "unknown cost, running alone"},
		{"known denied behind unknown", okSample(), cost, []Running{{Unknown: true, Admitted: time.Now().Add(-time.Hour)}}, false, "waiting for an unknown-cost job to finish"},
		{"ram short", Sample{Cores: 4, Load1: 0, MemTotalKB: 8 * gb, MemAvailableKB: gbs(1.5), CPUPressure10: 0, MemPressure10: 0}, cost, nil, false, "need 1.2 GB, have 0.5 GB free above the 1.0 GB floor"},
		{"ram ok", okSample(), cost, nil, true, ""},
		{"recent reservation blocks second", Sample{Cores: 8, Load1: 0, MemTotalKB: 8 * gb, MemAvailableKB: gbs(3), CPUPressure10: 0, MemPressure10: 0}, cost, []Running{recent(gbs(1.2), 1)}, false, "free above the"},
		{"old reservation does not", Sample{Cores: 8, Load1: 0, MemTotalKB: 8 * gb, MemAvailableKB: gbs(3), CPUPressure10: 0, MemPressure10: 0}, cost, []Running{old(gbs(1.2), 1)}, true, ""},
		{"memory unknown skips rule 3", Sample{Cores: 4, Load1: 0, MemTotalKB: -1, MemAvailableKB: -1, CPUPressure10: 0, MemPressure10: 0}, &Cost{PeakRSSKB: 100 * gb, CPUSeconds: 1, WallSeconds: 1}, nil, true, ""},
		{"memory pressure high", Sample{Cores: 4, Load1: 0, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb, CPUPressure10: 0, MemPressure10: 12}, cost, nil, false, "memory pressure 12% >= 10%"},
		{"cpu pressure high", Sample{Cores: 4, Load1: 0, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb, CPUPressure10: 62, MemPressure10: 0}, cost, nil, false, "cpu pressure 62% >= 40%"},
		{"psi unknown load low need", Sample{Cores: 4, Load1: 1, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb, CPUPressure10: -1, MemPressure10: -1}, cost, nil, true, ""},
		{"psi unknown load high need", Sample{Cores: 4, Load1: 3, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb, CPUPressure10: -1, MemPressure10: -1}, cost, nil, false, "load"},
		{"psi unknown recent cores counted", Sample{Cores: 4, Load1: 0.5, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb, CPUPressure10: -1, MemPressure10: -1}, cost, []Running{recent(0, 2)}, false, "load"},
		{"need floors at one core", Sample{Cores: 4, Load1: 2.5, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb, CPUPressure10: -1, MemPressure10: -1}, &Cost{PeakRSSKB: gb, CPUSeconds: 0.1, WallSeconds: 10}, nil, true, ""},
		{"wall zero needs one core", Sample{Cores: 4, Load1: 3.5, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb, CPUPressure10: -1, MemPressure10: -1}, &Cost{PeakRSSKB: gb, CPUSeconds: 9, WallSeconds: 0}, nil, false, "load"},
		{"all unknown", unknownAll, cost, nil, true, ""},
		{"never fits runs alone", Sample{Cores: 4, Load1: 0, MemTotalKB: 4 * gb, MemAvailableKB: 3 * gb, CPUPressure10: 0, MemPressure10: 0}, &Cost{PeakRSSKB: 4 * gb}, nil, true, ""},
		{"never fits not alone", Sample{Cores: 4, Load1: 0, MemTotalKB: 4 * gb, MemAvailableKB: 3 * gb, CPUPressure10: 0, MemPressure10: 0}, &Cost{PeakRSSKB: 4 * gb}, []Running{old(0, 1)}, false, "unknown cost, running alone"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := Decide(tc.s, tc.c, tc.run, lim())
			if ok != tc.wantOK {
				t.Fatalf("ok = %v (%q), want %v", ok, reason, tc.wantOK)
			}
			if !ok && !strings.Contains(reason, tc.reason) {
				t.Fatalf("reason %q lacks %q", reason, tc.reason)
			}
			if ok && reason != "" {
				t.Fatalf("ok with reason %q", reason)
			}
		})
	}
}

func TestFamily(t *testing.T) {
	tests := []struct {
		argv []string
		want string
	}{
		{[]string{"go", "test", "./internal/x/"}, "go test"},
		{[]string{"sh", "-c", "GOFLAGS=-p=1 flock /tmp/go-heavy.lock go test ./internal/x/"}, "flock go test"},
		{[]string{"sh", "-c", "go test -run TestX ./pkg && echo ok"}, "go test"},
		{[]string{"npx", "vitest", "run", "src/a.test.ts", "--maxWorkers=1"}, "npx vitest run"},
		{[]string{"cargo", "test", "-p", "foo"}, "cargo test"},
		{[]string{"pytest", "-x", "tests/"}, "pytest"},
		{[]string{"make", "-j4", "test"}, "make"},
		{[]string{"/usr/bin/python3", "-m", "pytest"}, "python3"},
		{[]string{"/usr/bin/go", "build", "./..."}, "go build"},
		{[]string{"bash", "-c", "go vet ./a ; go test"}, "go vet"},
		{[]string{"zsh", "-c", "a | b"}, "a"},
		{nil, ""},
	}
	for _, tc := range tests {
		if got := Family(tc.argv); got != tc.want {
			t.Errorf("Family(%q) = %q, want %q", tc.argv, got, tc.want)
		}
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFloor(t *testing.T) {
	total := 8 * gb
	s := Sample{MemTotalKB: total}
	t.Run("earlyoom -m 15", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "proc/100/comm"), "bash\n")
		writeFile(t, filepath.Join(root, "proc/200/comm"), "earlyoom\n")
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-m\x0015,10\x00-r\x0060\x00")
		want := total*15/100 + 256*1024
		if got := floorAt(root, s); got != want {
			t.Fatalf("floor = %d, want %d", got, want)
		}
	})
	t.Run("earlyoom no -m", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "proc/200/comm"), "earlyoom\n")
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-r\x0060\x00")
		want := total*10/100 + 256*1024
		if got := floorAt(root, s); got != want {
			t.Fatalf("floor = %d, want %d", got, want)
		}
	})
	t.Run("earlyoom -M only and both", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "proc/200/comm"), "earlyoom\n")
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-M\x00500000,300000\x00")
		if got, want := floorAt(root, s), int64(500000+256*1024); got != want {
			t.Fatalf("-M only: floor = %d, want %d", got, want)
		}
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-m\x0015\x00-M\x00500000\x00")
		if got, want := floorAt(root, s), int64(500000+256*1024); got != want {
			t.Fatalf("lower of both: floor = %d, want %d", got, want)
		}
		writeFile(t, filepath.Join(root, "proc/200/cmdline"), "earlyoom\x00-m\x005\x00-M2000000\x00")
		if got, want := floorAt(root, s), total*5/100+256*1024; got != want {
			t.Fatalf("pct lower: floor = %d, want %d", got, want)
		}
	})
	t.Run("no earlyoom", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "proc/1/comm"), "init\n")
		if got := floorAt(root, s); got != max(gb, total/10) {
			t.Fatalf("floor = %d", got)
		}
		if got := floorAt(root, Sample{MemTotalKB: 64 * gb}); got != 64*gb/10 {
			t.Fatalf("big host floor = %d", got)
		}
		if got := floorAt(root, Sample{MemTotalKB: -1}); got != gb {
			t.Fatalf("unknown total floor = %d", got)
		}
	})
	t.Run("min_free_mb replaces", func(t *testing.T) {
		mb := 2048
		l := LimitsFor(Sample{MemTotalKB: total}, config.Machine{MinFreeMB: &mb})
		if l.Floor != 2048*1024 {
			t.Fatalf("floor = %d", l.Floor)
		}
		l = limitsFrom(Sample{MemTotalKB: total}, nil, nil, t.TempDir())
		if l.MaxCPUPressure != 40 {
			t.Fatalf("max cpu pressure = %v", l.MaxCPUPressure)
		}
		p := 55.0
		l = limitsFrom(Sample{MemTotalKB: total}, nil, &p, t.TempDir())
		if l.MaxCPUPressure != 55 {
			t.Fatalf("max cpu pressure = %v", l.MaxCPUPressure)
		}
	})
}

func TestWorkers(t *testing.T) {
	l := Limits{Floor: gb}
	tests := []struct {
		s    Sample
		want int
	}{
		{Sample{Cores: 4, Load1: 0.5, MemAvailableKB: -1}, 3},
		{Sample{Cores: 4, Load1: 9, MemAvailableKB: -1}, 1},
		{Sample{Cores: 4, Load1: -1, MemAvailableKB: -1}, 4},
		{Sample{Cores: 8, Load1: 0, MemAvailableKB: 3*gb + gb/2}, 2},
		{Sample{Cores: 8, Load1: 0, MemAvailableKB: gb / 2}, 1},
	}
	for i, tc := range tests {
		if got := Workers(tc.s, l); got != tc.want {
			t.Errorf("case %d: Workers = %d, want %d", i, got, tc.want)
		}
	}
}

func finished(sig string, rss int64, cpu, wall float64) *jobs.Job {
	start := time.Now().Add(-time.Duration(wall * float64(time.Second)))
	end := time.Now()
	code := 0
	return &jobs.Job{Signature: sig, Argv: strings.Fields(sig), PID: 42, ChildStarted: &start, Ended: &end, ExitCode: &code, PeakRSSKB: rss, CPUSeconds: cpu}
}

func TestRecordSkips(t *testing.T) {
	code := func(n int) *int { return &n }
	cases := map[string]func(j *jobs.Job){
		"no pid":       func(j *jobs.Job) { j.PID = 0 },
		"stopped":      func(j *jobs.Job) { j.Stopped = true },
		"not started":  func(j *jobs.Job) { j.ChildStarted = nil },
		"exit 125":     func(j *jobs.Job) { j.ExitCode = code(125) },
		"exit 127":     func(j *jobs.Job) { j.ExitCode = code(127) },
		"signal exit":  func(j *jobs.Job) { j.ExitCode = code(137) },
		"no exit code": func(j *jobs.Job) { j.ExitCode = nil },
		"zero peak":    func(j *jobs.Job) { j.PeakRSSKB = 0 },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			j := finished("go test ./a", 1000, 2, 3)
			mut(j)
			if err := Record(dir, j); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "costs.jsonl")); err == nil {
				t.Fatal("line written")
			}
		})
	}
	t.Run("normal and nonzero exit recorded", func(t *testing.T) {
		dir := t.TempDir()
		if err := Record(dir, finished("go test ./a", 1000, 2, 3)); err != nil {
			t.Fatal(err)
		}
		j := finished("go test ./a", 2000, 2, 3)
		j.ExitCode = code(1)
		if err := Record(dir, j); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(dir, "costs.jsonl"))
		if n := strings.Count(string(b), "\n"); n != 2 {
			t.Fatalf("lines = %d: %s", n, b)
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(strings.Split(string(b), "\n")[0]), &line); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"signature", "family", "peak_rss_kb", "cpu_seconds", "wall_seconds", "time"} {
			if _, ok := line[k]; !ok {
				t.Errorf("line lacks %q: %s", k, b)
			}
		}
		if line["family"] != "go test" {
			t.Errorf("family = %v", line["family"])
		}
	})
}

func TestCosts(t *testing.T) {
	dir := t.TempDir()
	if ex, fam, err := Costs(dir); err != nil || len(ex) != 0 || len(fam) != 0 {
		t.Fatalf("missing file: %v %v %v", ex, fam, err)
	}
	// Seven runs of one signature: only the last five count.
	for i, rss := range []int64{9000, 8000, 100, 200, 300, 400, 250} {
		if err := Record(dir, finished("go test ./a", rss, float64(i+1), float64(10*(i+1)))); err != nil {
			t.Fatal(err)
		}
	}
	// A second signature in the same family, and a malformed line.
	f, _ := os.OpenFile(filepath.Join(dir, "costs.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	fmt.Fprintln(f, "not json")
	fmt.Fprintln(f, `{"signature":"","family":"go test"}`)
	f.Close()
	if err := Record(dir, finished("go test ./b", 5000, 1, 1)); err != nil {
		t.Fatal(err)
	}
	ex, fam, err := Costs(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := ex["go test ./a"]
	if a.PeakRSSKB != 400 || a.Runs != 5 {
		t.Fatalf("exact a = %+v", a)
	}
	// Last five cpu = 3,4,5,6,7 -> median 5; wall 30..70 -> 50.
	if a.CPUSeconds != 5 || a.WallSeconds < 49.9 || a.WallSeconds > 50.1 {
		t.Fatalf("medians = %+v", a)
	}
	b := ex["go test ./b"]
	if b.PeakRSSKB != 5000 || b.Runs != 1 {
		t.Fatalf("exact b = %+v", b)
	}
	// Family: largest of the signatures' folds (a: 400 over 5 runs, b: 5000).
	g := fam["go test"]
	if g.Runs != 6 || g.PeakRSSKB != 5000 {
		t.Fatalf("family = %+v", g)
	}
	// A heavy signature stays in the family until 50 newer lines push it out.
	d3 := t.TempDir()
	_ = Record(d3, finished("go test ./heavy", 9000, 4, 2))
	for i := 0; i < 49; i++ {
		_ = Record(d3, finished("go test ./light", 100, 1, 2))
	}
	_, fam3, _ := Costs(d3)
	if fam3["go test"].PeakRSSKB != 9000 || fam3["go test"].CPUSeconds/fam3["go test"].WallSeconds < 1.9 {
		t.Fatalf("heavy member forgotten: %+v", fam3["go test"])
	}
	_ = Record(d3, finished("go test ./light", 100, 1, 2))
	_, fam3, _ = Costs(d3)
	if fam3["go test"].PeakRSSKB != 100 {
		t.Fatalf("heavy member not aged out: %+v", fam3["go test"])
	}
	// Even count median: two runs.
	d2 := t.TempDir()
	_ = Record(d2, finished("x y", 1, 1, 2))
	_ = Record(d2, finished("x y", 1, 3, 4))
	ex2, _, _ := Costs(d2)
	if ex2["x y"].CPUSeconds != 2 || ex2["x y"].WallSeconds < 2.9 || ex2["x y"].WallSeconds > 3.1 {
		t.Fatalf("even median = %+v", ex2["x y"])
	}
}

func TestListRunningCleansDead(t *testing.T) {
	dir := t.TempDir()
	// A finished process: recorded pid, then waited.
	c := exec.Command("true")
	if err := c.Start(); err != nil {
		t.Skip("no true")
	}
	deadPID := c.Process.Pid
	_ = c.Wait()
	if jobs.PIDAlive(deadPID, jobs.ProcStart(deadPID)) {
		t.Skip("pid still visible")
	}
	put := func(name string, r Running) string {
		b, _ := json.Marshal(r)
		p := filepath.Join(dir, name)
		writeFile(t, p, string(b))
		return p
	}
	dead := put(fmt.Sprintf("%d-jdead", deadPID), Running{PID: deadPID, Start: "1", JobID: "jdead", Admitted: time.Now()})
	reused := put(fmt.Sprintf("%d-jreuse", os.Getpid()), Running{PID: os.Getpid(), Start: "bogus-token", JobID: "jreuse", Admitted: time.Now()})
	live := put(fmt.Sprintf("%d-jlive", os.Getpid()), Running{PID: os.Getpid(), Start: jobs.ProcStart(os.Getpid()), JobID: "jlive", Admitted: time.Now()})
	got, err := listRunning(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].JobID != "jlive" {
		t.Fatalf("running = %+v", got)
	}
	for _, p := range []string{dead, reused} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s not removed", p)
		}
	}
	if _, err := os.Stat(live); err != nil {
		t.Error("live file removed")
	}
}

// fixture for Wait tests

func fastPoll(t *testing.T) {
	old := pollEvery
	pollEvery = 10 * time.Millisecond
	t.Cleanup(func() { pollEvery = old })
}

func fakeHost(t *testing.T, f func() (Sample, error)) {
	old := hostFn
	hostFn = f
	t.Cleanup(func() { hostFn = old })
}

func newJob(t *testing.T, jobsDir, id, sig string, stopped bool) *jobs.Job {
	t.Helper()
	j := jobs.Job{ID: id, Argv: strings.Fields(sig), Signature: sig, Log: filepath.Join(jobsDir, id+".log"), Stopped: stopped, Started: time.Now()}
	b, _ := json.Marshal(j)
	writeFile(t, filepath.Join(jobsDir, id+".json"), string(b))
	writeFile(t, j.Log, "")
	return &j
}

func TestWaitConcurrentUnknownAdmitsOne(t *testing.T) {
	fastPoll(t)
	fakeHost(t, func() (Sample, error) { return okSample(), nil })
	jd, runDir, hist := t.TempDir(), t.TempDir(), t.TempDir()
	j1 := newJob(t, jd, "j1", "mystery one", false)
	j2 := newJob(t, jd, "j2", "other two", false)
	var admitted atomic.Int32
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, j := range []*jobs.Job{j1, j2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := Wait(ctx, hist, runDir, j, lim()); err == nil {
				admitted.Add(1)
			}
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for admitted.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if n := admitted.Load(); n != 1 {
		t.Fatalf("admitted = %d, want 1", n)
	}
	// The first job exits: remove its running file; the second is admitted.
	files, _ := filepath.Glob(filepath.Join(runDir, fmt.Sprintf("%d-*", os.Getpid())))
	if len(files) != 1 {
		t.Fatalf("running files = %v", files)
	}
	os.Remove(files[0])
	deadline = time.Now().Add(5 * time.Second)
	for admitted.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	wg.Wait()
	if n := admitted.Load(); n != 2 {
		t.Fatalf("admitted = %d, want 2", n)
	}
	// The loser had a queue reason while it waited.
	var withReason int
	for _, id := range []string{"j1", "j2"} {
		if r, _ := jobs.Get(jd, id); r.QueueReason != "" {
			withReason++
		}
	}
	if withReason != 1 {
		t.Fatalf("jobs with queue reason = %d, want 1", withReason)
	}
}

func TestWaitHostFlipsToOK(t *testing.T) {
	fastPoll(t)
	var calls atomic.Int32
	fakeHost(t, func() (Sample, error) {
		s := okSample()
		if calls.Add(1) < 4 {
			s.CPUPressure10 = 90
		}
		return s, nil
	})
	jd, runDir, hist := t.TempDir(), t.TempDir(), t.TempDir()
	j := newJob(t, jd, "j1", "go test ./a", false)
	if err := Record(hist, finished("go test ./a", gb, 2, 2)); err != nil {
		t.Fatal(err)
	}
	if err := Wait(context.Background(), hist, runDir, j, lim()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() < 4 {
		t.Fatalf("host calls = %d", calls.Load())
	}
	b, err := os.ReadFile(filepath.Join(runDir, fmt.Sprintf("%d-j1", os.Getpid())))
	if err != nil {
		t.Fatal(err)
	}
	var r Running
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if r.Unknown || r.ReservedKB != gbs(1.2) || r.CoresNeeded != 1 || r.JobID != "j1" || r.PID != os.Getpid() {
		t.Fatalf("running = %+v", r)
	}
	if rec, _ := jobs.Get(jd, "j1"); rec.QueueReason == "" {
		t.Fatal("no queue reason recorded while waiting")
	}
}

func TestWaitStopped(t *testing.T) {
	fastPoll(t)
	fakeHost(t, func() (Sample, error) { return okSample(), nil })
	jd, runDir := t.TempDir(), t.TempDir()
	j := newJob(t, jd, "j1", "go test", true)
	err := Wait(context.Background(), t.TempDir(), runDir, j, lim())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	j2 := newJob(t, jd, "j2", "go test", false)
	if err := Wait(ctx, t.TempDir(), runDir, j2, lim()); !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx err = %v", err)
	}
}

func TestWaitCostsErrorFallsBackToUnknown(t *testing.T) {
	fastPoll(t)
	fakeHost(t, func() (Sample, error) { return okSample(), nil })
	jd, runDir := t.TempDir(), t.TempDir()
	// histDir is a regular file: reading <histDir>/costs.jsonl fails with ENOTDIR.
	hist := filepath.Join(t.TempDir(), "afile")
	writeFile(t, hist, "x")
	j := newJob(t, jd, "j1", "go test ./a", false)
	if err := Wait(context.Background(), hist, runDir, j, lim()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(runDir, fmt.Sprintf("%d-j1", os.Getpid())))
	var r Running
	_ = json.Unmarshal(b, &r)
	if !r.Unknown {
		t.Fatalf("running = %+v, want Unknown", r)
	}
	log, _ := os.ReadFile(j.Log)
	if !strings.Contains(string(log), "costs") {
		t.Fatalf("log = %q", log)
	}
}

func TestInstallSetsHooks(t *testing.T) {
	oa, oe := jobs.Admit, jobs.OnExit
	t.Cleanup(func() { jobs.Admit, jobs.OnExit = oa, oe })
	jobs.Admit, jobs.OnExit = nil, nil
	Install()
	if jobs.Admit == nil || jobs.OnExit == nil {
		t.Fatal("hooks not set")
	}
}

func TestRunningDir(t *testing.T) {
	d, err := RunningDir()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && d != fmt.Sprintf("/tmp/spindle-%d/running", os.Getuid()) {
		t.Fatalf("dir = %s", d)
	}
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		t.Fatalf("not created: %v", err)
	}
}

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	return dir
}

func fakeRunningDir(t *testing.T) string {
	dir := t.TempDir()
	old := runningDirFn
	runningDirFn = func() (string, error) { return dir, nil }
	t.Cleanup(func() { runningDirFn = old })
	return dir
}

func TestOnExitRecordsAndFreesSlot(t *testing.T) {
	repo := gitRepo(t)
	runDir := fakeRunningDir(t)
	jd := t.TempDir()
	j := finished("go test ./a", 4000, 2, 3)
	j.ID, j.Dir, j.Log = "j1", repo, filepath.Join(jd, "j1.log")
	writeFile(t, j.Log, "")
	slot := runningPath(runDir, "j1")
	writeFile(t, slot, "{}")
	onExit(j)
	if _, err := os.Stat(slot); err == nil {
		t.Fatal("running file not removed")
	}
	b, err := os.ReadFile(filepath.Join(repo, ".spindle", "history", "costs.jsonl"))
	if err != nil || !strings.Contains(string(b), `"peak_rss_kb":4000`) {
		t.Fatalf("costs = %q, %v", b, err)
	}
}

func TestAdmitJobUsesHostAndWritesRunningFile(t *testing.T) {
	fastPoll(t)
	fakeHost(t, func() (Sample, error) { return okSample(), nil })
	runDir := fakeRunningDir(t)
	jd := t.TempDir()
	j := newJob(t, jd, "j1", "go test ./a", false)
	j.Dir = gitRepo(t)
	if err := admitJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(runningPath(runDir, "j1")); err != nil {
		t.Fatalf("no running file: %v", err)
	}
}

func TestWaitWritesSameReasonOnce(t *testing.T) {
	fastPoll(t)
	var calls atomic.Int32
	fakeHost(t, func() (Sample, error) {
		s := okSample()
		if calls.Add(1) < 6 {
			s.CPUPressure10 = 90
		}
		return s, nil
	})
	jd, runDir, hist := t.TempDir(), t.TempDir(), t.TempDir()
	j := newJob(t, jd, "j1", "go test ./a", false)
	if err := Record(hist, finished("go test ./a", gb, 2, 2)); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(jd, "j1.json")
	var mtimes int
	var last time.Time
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if st, err := os.Stat(rec); err == nil && st.ModTime() != last {
				last = st.ModTime()
				mtimes++
			}
			time.Sleep(time.Millisecond)
		}
	}()
	if err := Wait(context.Background(), hist, runDir, j, lim()); err != nil {
		t.Fatal(err)
	}
	close(stop)
	<-done
	if mtimes > 2 { // the initial file plus one reason write
		t.Fatalf("record rewritten %d times for one reason", mtimes)
	}
}
