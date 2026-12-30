package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/admit"
	"github.com/stanlrt/spindle/internal/config"
)

func writeUserConfig(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "spindle"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spindle", "config.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAdmitOptionsReadsMachineConfig(t *testing.T) {
	e := newEnv(t)
	writeUserConfig(t, "[machine]\nmin_free_mb = 3072\nmax_cpu_pressure = 55.5\ncontain = \"on\"\n")

	m, err := AdmitOptions().Machine(e.root)
	if err != nil {
		t.Fatalf("Machine: %v", err)
	}
	if m.MinFreeMB == nil || *m.MinFreeMB != 3072 {
		t.Errorf("MinFreeMB = %v, want 3072", m.MinFreeMB)
	}
	if m.MaxCPUPressure == nil || *m.MaxCPUPressure != 55.5 {
		t.Errorf("MaxCPUPressure = %v, want 55.5", m.MaxCPUPressure)
	}
	if m.Contain != config.ContainOn {
		t.Errorf("Contain = %q, want %q", m.Contain, config.ContainOn)
	}

	// workersFor follows [machine] min_free_mb from the config.
	const gb = int64(1024 * 1024)
	smp := admit.Sample{Cores: 8, Load1: 0, MemTotalKB: 8 * gb, MemAvailableKB: 6 * gb}
	cfg, _, err := config.Load(e.root)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if got := workersFor(smp, cfg); got != 3 {
		t.Errorf("workersFor(min_free_mb=3072) = %d, want 3", got)
	}

	writeUserConfig(t, "[machine]\nmin_free_mb = 5120\n")
	cfg, _, err = config.Load(e.root)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if got := workersFor(smp, cfg); got != 1 {
		t.Errorf("workersFor(min_free_mb=5120) = %d, want 1", got)
	}

	// A broken config surfaces its error to AdmitOptions().Machine.
	writeUserConfig(t, "[machine]\nmin_free_mb = -5\n")
	if _, err := AdmitOptions().Machine(e.root); err == nil {
		t.Error("AdmitOptions().Machine with broken config returned nil error")
	}
}
