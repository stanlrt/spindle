package admit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/workspace"
)

const mb = int64(1024) // KB per MB

func TestMemoryCapKB(t *testing.T) {
	s := Sample{MemTotalKB: 8 * gb}
	l := Limits{Floor: gb}
	clamp := 7 * gb
	tests := []struct {
		name string
		s    Sample
		c    *Cost
		want int64
	}{
		{"1 GB peak gives 1.5 GB", s, &Cost{PeakRSSKB: gb}, gb * 3 / 2},
		{"200 MB peak gives 712 MB", s, &Cost{PeakRSSKB: 200 * mb}, 712 * mb},
		{"2 GB peak gives 3 GB", s, &Cost{PeakRSSKB: 2 * gb}, 3 * gb},
		{"clamped at total minus floor", s, &Cost{PeakRSSKB: 6 * gb}, clamp},
		{"never fits gets total minus floor", s, &Cost{PeakRSSKB: 7 * gb}, clamp},
		{"unknown family gets total minus floor", s, nil, clamp},
		{"unknown host memory gives 0", Sample{MemTotalKB: -1}, &Cost{PeakRSSKB: gb}, 0},
		{"unknown host memory and no cost gives 0", Sample{MemTotalKB: -1}, nil, 0},
		{"floor above total gives 0", Sample{MemTotalKB: gb / 2}, nil, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := memoryCapKB(tc.s, tc.c, l); got != tc.want {
				t.Fatalf("cap = %d KB, want %d", got, tc.want)
			}
		})
	}
}

func TestScopeMode(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		in   *bool
		want string
	}{"nil": {nil, "auto"}, "true": {&yes, "on"}, "false": {&no, "off"}} {
		if got := scopeMode(tc.in); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestDecidePSIReservedCores(t *testing.T) {
	cost := &Cost{PeakRSSKB: gb, CPUSeconds: 4, WallSeconds: 2} // 2 cores
	recent := func(cores float64) Running {
		return Running{CoresNeeded: cores, Admitted: time.Now().Add(-5 * time.Second)}
	}
	old := Running{CoresNeeded: 4, Admitted: time.Now().Add(-5 * time.Minute)}
	s := okSample() // 4 cores, PSI present at 1%
	if ok, why := Decide(s, cost, []Running{recent(3)}, lim()); ok || !strings.Contains(why, "reserved") {
		t.Fatalf("3 reserved + 2 needed > 4 cores admitted: %v %q", ok, why)
	}
	if ok, why := Decide(s, cost, []Running{recent(2)}, lim()); !ok {
		t.Fatalf("2 reserved + 2 needed fits: %q", why)
	}
	if ok, why := Decide(s, cost, []Running{old}, lim()); !ok {
		t.Fatalf("expired reservation counted: %q", why)
	}
	big := &Cost{PeakRSSKB: gb, CPUSeconds: 80, WallSeconds: 10} // 8 cores on a 4-core host
	if ok, why := Decide(s, big, nil, lim()); !ok {
		t.Fatalf("a lone job larger than the host must run: %q", why)
	}
}

func TestDecideAloneKeepsMemoryChecks(t *testing.T) {
	low := Sample{Cores: 4, Load1: 0, MemTotalKB: 8 * gb, MemAvailableKB: gb / 2, CPUPressure10: 0, MemPressure10: 0}
	hot := okSample()
	hot.MemPressure10 = 30
	fit := &Cost{PeakRSSKB: 8 * gb}
	for name, tc := range map[string]struct {
		s      Sample
		c      *Cost
		reason string
	}{
		"unknown below floor":        {low, nil, "floor"},
		"unknown under pressure":     {hot, nil, "memory pressure"},
		"never fits below floor":     {low, fit, "floor"},
		"never fits under pressure":  {hot, fit, "memory pressure"},
		"unknown, floor equals free": {Sample{Cores: 4, MemTotalKB: 8 * gb, MemAvailableKB: gb, CPUPressure10: 0, MemPressure10: 0}, nil, "floor"},
	} {
		t.Run(name, func(t *testing.T) {
			ok, why := Decide(tc.s, tc.c, nil, lim())
			if ok || !strings.Contains(why, tc.reason) {
				t.Fatalf("ok=%v reason=%q, want denial containing %q", ok, why, tc.reason)
			}
		})
	}
	if ok, why := Decide(okSample(), nil, nil, lim()); !ok {
		t.Fatalf("unknown on a healthy idle host: %q", why)
	}
	// CPU pressure never gates an unknown job (only memory does).
	cpu := okSample()
	cpu.CPUPressure10 = 90
	if ok, why := Decide(cpu, nil, nil, lim()); !ok {
		t.Fatalf("cpu pressure must not gate an unknown job: %q", why)
	}
}

func TestRecordOOM(t *testing.T) {
	code := func(n int) *int { return &n }
	read := func(dir string) costLine {
		b, err := os.ReadFile(filepath.Join(dir, "costs.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var l costLine
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(b))), &l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	t.Run("records at least the cap", func(t *testing.T) {
		dir := t.TempDir()
		j := finished("go test ./a", 300*mb, 2, 3)
		j.ExitCode, j.OOMKilled, j.MemoryMaxKB = code(137), true, 712*mb
		if err := Record(dir, j); err != nil {
			t.Fatal(err)
		}
		l := read(dir)
		if l.PeakRSSKB != 712*mb || !l.Killed {
			t.Fatalf("line = %+v", l)
		}
	})
	t.Run("sampled peak above cap wins", func(t *testing.T) {
		dir := t.TempDir()
		j := finished("go test ./a", 900*mb, 2, 3)
		j.ExitCode, j.OOMKilled, j.MemoryMaxKB = code(143), true, 712*mb
		if err := Record(dir, j); err != nil {
			t.Fatal(err)
		}
		if l := read(dir); l.PeakRSSKB != 900*mb || !l.Killed {
			t.Fatalf("line = %+v", l)
		}
	})
	t.Run("no cap and no sample is skipped", func(t *testing.T) {
		dir := t.TempDir()
		j := finished("go test ./a", 0, 2, 3)
		j.ExitCode, j.OOMKilled = code(137), true
		if err := Record(dir, j); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "costs.jsonl")); err == nil {
			t.Fatal("line written")
		}
	})
	t.Run("signal kill without a scope is recorded as killed", func(t *testing.T) {
		for _, c := range []int{137, 143} {
			dir := t.TempDir()
			j := finished("go test ./a", 3*gb, 2, 3)
			j.ExitCode = code(c)
			if err := Record(dir, j); err != nil {
				t.Fatal(err)
			}
			if l := read(dir); l.PeakRSSKB != 3*gb || !l.Killed {
				t.Fatalf("exit %d: line = %+v", c, l)
			}
			_, fam, _ := Costs(dir)
			if fam["go test"].PeakRSSKB != 3*gb {
				t.Fatalf("family = %+v", fam["go test"])
			}
		}
	})
	t.Run("the command's own crash is not killed", func(t *testing.T) {
		for _, c := range []int{134, 139} {
			dir := t.TempDir()
			j := finished("go test ./a", 3*gb, 2, 3)
			j.ExitCode = code(c)
			if err := Record(dir, j); err != nil {
				t.Fatal(err)
			}
			if l := read(dir); l.Killed {
				t.Fatalf("exit %d marked killed: %+v", c, l)
			}
		}
	})
	t.Run("the family learns from the peak with nested jobs", func(t *testing.T) {
		dir := t.TempDir()
		j := finished("go test ./a", 1*gb, 2, 3)
		j.PeakTotalRSSKB = 3 * gb
		if err := Record(dir, j); err != nil {
			t.Fatal(err)
		}
		if l := read(dir); l.PeakRSSKB != 3*gb {
			t.Fatalf("line = %+v, want the total peak", l)
		}
	})
	t.Run("stopped signal exit is skipped", func(t *testing.T) {
		dir := t.TempDir()
		j := finished("go test ./a", 3*gb, 2, 3)
		j.ExitCode, j.Stopped = code(143), true
		if err := Record(dir, j); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "costs.jsonl")); err == nil {
			t.Fatal("line written")
		}
	})
	t.Run("stopped oom is skipped", func(t *testing.T) {
		dir := t.TempDir()
		j := finished("go test ./a", 300*mb, 2, 3)
		j.ExitCode, j.OOMKilled, j.Stopped = code(143), true, true
		if err := Record(dir, j); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "costs.jsonl")); err == nil {
			t.Fatal("line written")
		}
	})
	t.Run("a normal run has no oom flag and the family learns the cap", func(t *testing.T) {
		dir := t.TempDir()
		if err := Record(dir, finished("go test ./a", 100*mb, 2, 3)); err != nil {
			t.Fatal(err)
		}
		if l := read(dir); l.Killed {
			t.Fatal("oom flag on a normal run")
		}
		j := finished("go test ./b", 300*mb, 2, 3)
		j.ExitCode, j.OOMKilled, j.MemoryMaxKB = code(137), true, 712*mb
		if err := Record(dir, j); err != nil {
			t.Fatal(err)
		}
		_, fam, err := Costs(dir)
		if err != nil || fam["go test"].PeakRSSKB != 712*mb {
			t.Fatalf("family = %+v, %v", fam["go test"], err)
		}
	})
}

// admitFixture builds a repo, a running dir, a fixed host and a pinned floor
// (1 GB), so nothing depends on the live machine.
func admitFixture(t *testing.T, userConfig string) (repo, runDir, jd string) {
	t.Helper()
	fastPoll(t)
	fakeHost(t, func() (Sample, error) { return okSample(), nil })
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	writeFile(t, filepath.Join(xdg, "spindle", "config.toml"), "[machine]\nmin_free_mb = 1024\n"+userConfig)
	return gitRepo(t), fakeRunningDir(t), t.TempDir()
}

func seedCost(t *testing.T, repo string, j *jobs.Job) {
	t.Helper()
	dir, err := workspace.HistoryPath(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Record(dir, j); err != nil {
		t.Fatal(err)
	}
}

func TestAdmitJobSetsCapAndScopeMode(t *testing.T) {
	cases := []struct {
		name, cfg, mode string
		peak            int64
		want            int64
	}{
		{"known peak 1 GB, mode auto", "", "auto", gb, gb * 3 / 2},
		{"known peak 200 MB, mode on", "systemd_scope = true\n", "on", 200 * mb, 712 * mb},
		{"clamped, mode off", "systemd_scope = false\n", "off", 6 * gb, 7 * gb},
		{"never fits runs alone at total minus floor", "", "auto", 7 * gb, 7 * gb},
		{"unknown family gets total minus floor", "", "auto", 0, 7 * gb},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, _, jd := admitFixture(t, tc.cfg)
			if tc.peak > 0 {
				seedCost(t, repo, finished("go test ./a", tc.peak, 2, 2))
			}
			j := newJob(t, jd, "j1", "go test ./a", false)
			j.Dir = repo
			if err := admitJob(context.Background(), j); err != nil {
				t.Fatal(err)
			}
			if j.MemoryMaxKB != tc.want || j.ScopeMode != tc.mode {
				t.Fatalf("cap=%d mode=%q, want %d %q", j.MemoryMaxKB, j.ScopeMode, tc.want, tc.mode)
			}
		})
	}
}

func TestAdmitJobFamilyCostSetsCap(t *testing.T) {
	repo, _, jd := admitFixture(t, "")
	seedCost(t, repo, finished("go test ./a", gb, 2, 2))
	j := newJob(t, jd, "j1", "go test ./other", false) // other signature, same family
	j.Dir = repo
	if err := admitJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if j.MemoryMaxKB != gb*3/2 {
		t.Fatalf("cap = %d", j.MemoryMaxKB)
	}
}

func TestAdmitJobUnknownHostMemoryNoCap(t *testing.T) {
	repo, _, jd := admitFixture(t, "")
	fakeHost(t, func() (Sample, error) {
		return Sample{Cores: 4, Load1: -1, MemTotalKB: -1, MemAvailableKB: -1, CPUPressure10: -1, MemPressure10: -1}, nil
	})
	seedCost(t, repo, finished("go test ./a", gb, 2, 2))
	j := newJob(t, jd, "j1", "go test ./a", false)
	j.Dir = repo
	if err := admitJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if j.MemoryMaxKB != 0 || j.ScopeMode != "auto" {
		t.Fatalf("cap=%d mode=%q", j.MemoryMaxKB, j.ScopeMode)
	}
}

func TestAdmitJobBrokenLayerKeepsScopeWithFloorCap(t *testing.T) {
	repo, _, jd := admitFixture(t, "systemd_scope = true\n")
	runningDirFn = func() (string, error) { return "", os.ErrPermission }
	j := newJob(t, jd, "j1", "go test ./a", false)
	j.Dir = repo
	if err := admitJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if j.ScopeMode != "on" || j.MemoryMaxKB <= 0 {
		t.Fatalf("cap=%d mode=%q: a failing admission layer dropped the scope", j.MemoryMaxKB, j.ScopeMode)
	}
	// An unusable lock file is also a broken layer.
	runDir := t.TempDir()
	runningDirFn = func() (string, error) { return filepath.Join(runDir, "missing"), nil }
	j2 := newJob(t, jd, "j2", "go test ./a", false)
	j2.Dir = repo
	if err := admitJob(context.Background(), j2); err != nil {
		t.Fatal(err)
	}
	if j2.ScopeMode != "on" || j2.MemoryMaxKB <= 0 {
		t.Fatalf("cap=%d mode=%q", j2.MemoryMaxKB, j2.ScopeMode)
	}
}

// aliveParent writes a record for a job whose supervisor is this test process.
func aliveParent(t *testing.T, jd, id, run string) {
	t.Helper()
	now := time.Now()
	p := jobs.Job{ID: id, Run: run, Argv: []string{"npm", "test"}, Signature: "npm test", Log: filepath.Join(jd, id+".log"),
		Started: now, SupervisorPID: os.Getpid(), SupervisorStart: jobs.ProcStart(os.Getpid()), PID: os.Getpid(), ChildStart: jobs.ProcStart(os.Getpid()), ChildStarted: &now}
	b, _ := json.Marshal(p)
	writeFile(t, filepath.Join(jd, id+".json"), string(b))
	writeFile(t, p.Log, "")
}

func TestAdmitJobNestedSkipsAdmission(t *testing.T) {
	repo, runDir, jd := admitFixture(t, "")
	// The host is saturated: a normal job would queue for ever.
	fakeHost(t, func() (Sample, error) {
		s := okSample()
		s.CPUPressure10, s.MemPressure10 = 95, 95
		return s, nil
	})
	aliveParent(t, jd, "j0", "run-1")
	// An unknown-cost parent holds the running slot, as in the I5 deadlock.
	b, _ := json.Marshal(Running{PID: os.Getpid(), Start: jobs.ProcStart(os.Getpid()), JobID: "j0", Unknown: true, Admitted: time.Now()})
	writeFile(t, filepath.Join(runDir, "j0-slot"), string(b))
	seedCost(t, repo, finished("go test ./a", gb, 2, 2))
	j := newJob(t, jd, "j1", "go test ./a", false)
	j.Dir, j.Parent = repo, "j0@run-1"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := admitJob(ctx, j); err != nil {
		t.Fatalf("nested job queued: %v", err)
	}
	if _, err := os.Stat(runningPath(runDir, "j1")); err == nil {
		t.Fatal("a nested job must not take its own reservation")
	}
	if j.MemoryMaxKB != gb*3/2 || j.ScopeMode != "auto" {
		t.Fatalf("cap=%d mode=%q (contained under its own family cost)", j.MemoryMaxKB, j.ScopeMode)
	}
	// Its cost is still learned under its own family.
	repoJob := finished("go test ./a", 5*gb, 2, 2)
	onExit(&jobs.Job{ID: "j1", Dir: repo, Log: j.Log, PID: repoJob.PID, ChildStarted: repoJob.ChildStarted, Ended: repoJob.Ended, ExitCode: repoJob.ExitCode, PeakRSSKB: repoJob.PeakRSSKB, CPUSeconds: 2, Signature: "go test ./a", Argv: repoJob.Argv})
	hist, _ := workspace.HistoryPath(repo)
	_, fam, _ := Costs(hist)
	if fam["go test"].PeakRSSKB != 5*gb {
		t.Fatalf("family = %+v", fam["go test"])
	}
}

func TestAdmitJobParentNotAliveStillQueues(t *testing.T) {
	repo, _, _ := admitFixture(t, "")
	fakeHost(t, func() (Sample, error) {
		s := okSample()
		s.CPUPressure10 = 95
		return s, nil
	})
	seedCost(t, repo, finished("go test ./a", gb, 2, 2))
	cases := map[string]func(jd string){
		"parent record missing": func(string) {},
		"parent ended": func(jd string) {
			aliveParent(t, jd, "j0", "run-1")
			rec, _ := jobs.Get(jd, "j0")
			end := time.Now()
			rec.Ended = &end
			b, _ := json.Marshal(rec)
			writeFile(t, filepath.Join(jd, "j0.json"), string(b))
		},
		"run token differs": func(jd string) { aliveParent(t, jd, "j0", "run-OTHER") },
		"same job id":       func(jd string) { aliveParent(t, jd, "j1", "run-1") },
		"env only":          func(jd string) { aliveParent(t, jd, "j0", "run-1") },
		"no run token":      func(string) {},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			jd := t.TempDir()
			setup(jd)
			j := newJob(t, jd, "j1", "go test ./a", false)
			j.Dir, j.Parent = repo, "j0@run-1"
			if name == "same job id" {
				j.Parent = "j1@run-1"
				aliveParent(t, jd, "j1", "run-1") // its own record is alive and in the same run
			}
			if name == "env only" {
				j.Parent = ""
				t.Setenv("SPINDLE_PARENT_JOB", "j0@run-1")
			}
			if name == "no run token" {
				j.Parent = "j0"
				aliveParent(t, jd, "j0", "") // the record has no run either: only the guard refuses
			}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			if err := admitJob(ctx, j); err == nil {
				t.Fatal("admitted on a saturated host")
			}
		})
	}
}

func TestKilledLinesStayOutOfMedians(t *testing.T) {
	dir := t.TempDir()
	if err := Record(dir, finished("go test ./a", gb, 8, 4)); err != nil { // 8 cpu s, 4 wall s
		t.Fatal(err)
	}
	k := finished("go test ./a", 2*gb, 100, 1) // truncated run
	n := 137
	k.ExitCode = &n
	if err := Record(dir, k); err != nil {
		t.Fatal(err)
	}
	exact, fam, err := Costs(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []Cost{exact["go test ./a"], fam["go test"]} {
		if c.PeakRSSKB != 2*gb || c.CPUSeconds != 8 || c.WallSeconds < 3.9 || c.WallSeconds > 4.1 {
			t.Fatalf("cost = %+v", c)
		}
	}
}
