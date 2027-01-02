package jobs

import (
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPriorityNormalize(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want PriorityHint
	}{
		{"", PriorityNormal},
		{"normal", PriorityNormal},
		{" NORMAL ", PriorityNormal},
		{"high", PriorityHigh},
		{"High", PriorityHigh},
		{"urgent", PriorityUrgent},
		{" URGENT ", PriorityUrgent},
		{"unknown", PriorityNormal},
	}
	for _, tc := range cases {
		if got := NormalizePriority(tc.in); got != tc.want {
			t.Errorf("NormalizePriority(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBudgetWorkersSizing(t *testing.T) {
	t.Parallel()
	const gib = uint64(1 << 30)
	cases := []struct {
		name   string
		cpus   int
		ram    uint64
		hasRAM bool
		want   int
	}{
		{"1 core unknown ram", 1, 0, false, 1},
		{"2 cores 8 GiB", 2, 8 * gib, true, 1},
		{"4 cores 8 GiB", 4, 8 * gib, true, 2},
		{"8 cores 16 GiB", 8, 16 * gib, true, 4},
		{"16 cores 4 GiB ram-capped", 16, 4 * gib, true, 2},
		{"16 cores 1 GiB ram-capped to 1", 16, 1 * gib, true, 1},
		{"32 cores 64 GiB capped at 8", 32, 64 * gib, true, 8},
		{"12 cores unknown ram", 12, 0, false, 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := workersForHost(tc.cpus, tc.ram, tc.hasRAM); got != tc.want {
				t.Errorf("workersForHost(%d, %d, %v) = %d, want %d", tc.cpus, tc.ram, tc.hasRAM, got, tc.want)
			}
		})
	}
	if w := DefaultWorkers(); w < 1 {
		t.Fatalf("DefaultWorkers() = %d, want >= 1", w)
	}
}

func TestBudgetEnvRoundTrip(t *testing.T) {
	t.Parallel()
	b := Budget{Priority: PriorityHigh, Workers: 3}
	base := []string{
		"PATH=/usr/bin",
		EnvTaskPriority + "=normal",
		EnvWorkers + "=99",
		"KEEP=1",
	}
	applied := ApplyEnv(base, b)
	if !slices.Contains(applied, EnvTaskPriority+"=high") {
		t.Fatalf("missing %s=high in %v", EnvTaskPriority, applied)
	}
	if !slices.Contains(applied, EnvWorkers+"=3") {
		t.Fatalf("missing %s=3 in %v", EnvWorkers, applied)
	}
	if !slices.Contains(applied, "KEEP=1") {
		t.Fatalf("lost KEEP=1 in %v", applied)
	}
	countPrio := 0
	for _, kv := range applied {
		if strings.HasPrefix(kv, EnvTaskPriority+"=") {
			countPrio++
		}
	}
	if countPrio != 1 {
		t.Fatalf("expected exactly 1 %s entry, got %d in %v", EnvTaskPriority, countPrio, applied)
	}
	parsed := BudgetFromEnv(applied)
	if parsed != b {
		t.Fatalf("BudgetFromEnv = %+v, want %+v", parsed, b)
	}
}

func TestBudgetApplyToCmdAndProcess(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sh", "-c", "sleep 2")
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/c", "ping -n 3 127.0.0.1 >nul")
	}
	b := Budget{Priority: PriorityNormal, Workers: 2}
	cleanupPre, err := ApplyBudget(cmd, b)
	if err != nil {
		t.Fatalf("ApplyBudget pre-start: %v", err)
	}
	defer cleanupPre()
	if !slices.Contains(cmd.Env, EnvTaskPriority+"=normal") || !slices.Contains(cmd.Env, EnvWorkers+"=2") {
		t.Fatalf("ApplyBudget did not set env vars: %v", cmd.Env)
	}

	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	cleanupPost, err := ApplyBudget(cmd, b)
	if err != nil {
		t.Fatalf("ApplyBudget post-start: %v", err)
	}
	defer cleanupPost()

	if err := ApplyProcessPriority(cmd.Process.Pid, Budget{Priority: PriorityHigh, Workers: 2}); err != nil {
		t.Fatalf("ApplyProcessPriority(high): %v", err)
	}
	if err := ApplyProcessPriority(cmd.Process.Pid, Budget{Priority: PriorityUrgent, Workers: 2}); err != nil {
		t.Fatalf("ApplyProcessPriority(urgent): %v", err)
	}
	if err := ApplyProcessPriority(-1, b); err != nil {
		t.Fatalf("ApplyProcessPriority(-1): %v", err)
	}
	// Verify Budget.Normalize populates DefaultWorkers when Workers <= 0.
	norm := (Budget{Priority: PriorityUrgent}).Normalize()
	if norm.Priority != PriorityUrgent || norm.Workers != DefaultWorkers() {
		t.Fatalf("Normalize = %+v, want priority=urgent workers=%d", norm, DefaultWorkers())
	}
	if env := norm.Env(); !slices.Contains(env, EnvWorkers+"="+strconv.Itoa(DefaultWorkers())) {
		t.Fatalf("Env() = %v, missing default workers", env)
	}
}

func TestPriorityParseMeminfo(t *testing.T) {
	t.Parallel()
	meminfo := []byte("MemTotal:       16384000 kB\nMemFree:         1024000 kB\n")
	got, ok := parseMeminfoTotalBytes(meminfo)
	if !ok || got != 16384000*1024 {
		t.Fatalf("parseMeminfoTotalBytes = (%d, %v), want (%d, true)", got, ok, 16384000*1024)
	}
	if _, ok := parseMeminfoTotalBytes([]byte("MemFree: 1024 kB\n")); ok {
		t.Fatal("expected missing MemTotal to fail")
	}
}
