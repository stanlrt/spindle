package jobs

import (
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

const (
	// EnvTaskPriority carries the normalized task priority hint
	// ("normal", "high", or "urgent") into gate and session subprocesses.
	EnvTaskPriority = "SPINDLE_TASK_PRIORITY"
	// EnvWorkers carries the machine-sized parallelism hint into gate and
	// session subprocesses so tools can size themselves without hardcoded
	// language-specific flags in core Spindle.
	EnvWorkers = "SPINDLE_WORKERS"
)

// PriorityHint expresses a language-agnostic scheduling priority for a task or
// gate subprocess.
type PriorityHint string

const (
	PriorityNormal PriorityHint = "normal"
	PriorityHigh   PriorityHint = "high"
	PriorityUrgent PriorityHint = "urgent"
)

// NormalizePriority maps raw priority text to a canonical PriorityHint,
// defaulting empty or unrecognized values to PriorityNormal.
func NormalizePriority(raw string) PriorityHint {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(PriorityHigh):
		return PriorityHigh
	case string(PriorityUrgent):
		return PriorityUrgent
	default:
		return PriorityNormal
	}
}

// Budget describes the scheduling priority and worker parallelism hint for a
// subprocess.
type Budget struct {
	Priority PriorityHint
	Workers  int
}

// Normalize returns b with a canonical Priority and a positive machine-sized
// Workers count.
func (b Budget) Normalize() Budget {
	out := Budget{
		Priority: NormalizePriority(string(b.Priority)),
		Workers:  b.Workers,
	}
	if out.Workers <= 0 {
		out.Workers = DefaultWorkers()
	}
	return out
}

// DefaultBudget returns a machine-sized Budget for priority.
func DefaultBudget(priority PriorityHint) Budget {
	return Budget{
		Priority: NormalizePriority(string(priority)),
		Workers:  DefaultWorkers(),
	}
}

// Env returns the canonical SPINDLE_TASK_PRIORITY and SPINDLE_WORKERS
// environment entries for b.
func (b Budget) Env() []string {
	n := b.Normalize()
	return []string{
		EnvTaskPriority + "=" + string(n.Priority),
		EnvWorkers + "=" + strconv.Itoa(n.Workers),
	}
}

// ApplyEnv returns a copy of env with SPINDLE_TASK_PRIORITY and SPINDLE_WORKERS
// set from b, replacing any prior values for those keys.
func ApplyEnv(env []string, b Budget) []string {
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if key == EnvTaskPriority || key == EnvWorkers {
			continue
		}
		out = append(out, kv)
	}
	return append(out, b.Env()...)
}

// BudgetFromEnv extracts a normalized Budget from an environ-style slice,
// falling back to defaults when variables are missing or invalid.
func BudgetFromEnv(env []string) Budget {
	var b Budget
	for _, kv := range env {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch key {
		case EnvTaskPriority:
			b.Priority = NormalizePriority(val)
		case EnvWorkers:
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && n > 0 {
				b.Workers = n
			}
		}
	}
	return b.Normalize()
}

var (
	hostNumCPU   = runtime.NumCPU
	hostRAMBytes = probeHostRAMBytes
)

const (
	ramBytesPerWorker = 2 << 30 // 2 GiB per worker
	maxDefaultWorkers = 8
)

// DefaultWorkers computes a machine-sized worker count from host CPU cores and
// total memory, always returning at least 1.
func DefaultWorkers() int {
	ram, ok := hostRAMBytes()
	return workersForHost(hostNumCPU(), ram, ok)
}

func workersForHost(numCPU int, totalRAMBytes uint64, hasRAM bool) int {
	workers := min(max(numCPU/2, 1), maxDefaultWorkers)
	if hasRAM && totalRAMBytes > 0 {
		memWorkers := totalRAMBytes / ramBytesPerWorker
		if memWorkers < 1 {
			memWorkers = 1
		}
		if memWorkers < uint64(workers) {
			workers = int(memWorkers)
		}
	}
	return workers
}

// ApplyBudget injects SPINDLE_TASK_PRIORITY and SPINDLE_WORKERS into cmd.Env
// and applies OS-native scheduling/resource priority hints. When called before
// cmd.Start, it configures pre-start attributes where supported; when called
// after cmd.Start (cmd.Process != nil), it applies process-level priority hints
// and returns a cleanup callback for any OS handles acquired.
func ApplyBudget(cmd *exec.Cmd, b Budget) (func(), error) {
	noop := func() {}
	if cmd == nil {
		return noop, nil
	}
	norm := b.Normalize()
	baseEnv := cmd.Env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	cmd.Env = ApplyEnv(baseEnv, norm)
	if cmd.Process != nil && cmd.Process.Pid > 0 {
		return applyPlatformBudget(cmd.Process.Pid, norm)
	}
	applyPreStartBudget(cmd, norm)
	return noop, nil
}

// ApplyProcessPriority applies OS-native CPU and I/O priority hints to pid
// (or the current process when pid == 0). Permission and unsupported-platform
// errors are treated as best-effort no-ops.
func ApplyProcessPriority(pid int, b Budget) error {
	if pid < 0 {
		return nil
	}
	return applyProcessPriority(pid, b.Normalize())
}

// parseMeminfoTotalBytes extracts MemTotal in bytes from Linux /proc/meminfo.
func parseMeminfoTotalBytes(data []byte) (uint64, bool) {
	for line := range strings.Lines(string(data)) {
		rest, ok := strings.CutPrefix(line, "MemTotal:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, false
		}
		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || n == 0 {
			return 0, false
		}
		unit := "kb"
		if len(fields) >= 2 {
			unit = strings.ToLower(fields[1])
		}
		var mult uint64
		switch unit {
		case "b":
			mult = 1
		case "kb":
			mult = 1 << 10
		case "mb":
			mult = 1 << 20
		case "gb":
			mult = 1 << 30
		default:
			return 0, false
		}
		if n > math.MaxUint64/mult {
			return 0, false
		}
		return n * mult, true
	}
	return 0, false
}
