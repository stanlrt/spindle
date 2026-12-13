// Package admit decides whether the machine has headroom to start a heavy
// command now. It measures the host (pressure, load, free memory within a
// container limit), learns each command's peak memory and CPU time from
// history (the peak memory of the job's process tree), and admits jobs one at
// a time across the host, reserving the cost of each admitted job until the readings catch up. A broken admission layer
// never denies a job by itself.
package admit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/workspace"
)

const (
	// reserveWindow is how long an admitted job's cost is reserved on top of
	// the readings: pressure and load lag about that much.
	reserveWindow = 60 * time.Second
	// memPressureLimit is the memory pressure (some avg10, percent) at or
	// above which nothing starts.
	memPressureLimit = 10.0
	// defaultMaxCPUPressure is Limits.MaxCPUPressure unless configured.
	defaultMaxCPUPressure = 40.0
	// rssMargin multiplies a learned peak memory.
	rssMargin = 1.2
	// historyRuns is how many recent runs a cost folds.
	historyRuns = 5
	// familyLines is how many recent family lines a family cost folds.
	familyLines = 50
	// kbPerGB converts KB to GB.
	kbPerGB = 1024 * 1024
	// earlyoomHeadroomKB is kept above earlyoom's own threshold (256 MB).
	earlyoomHeadroomKB = 256 * 1024
	// earlyoomDefaultPercent is earlyoom's default -m value.
	earlyoomDefaultPercent = 10.0
	costsFile              = "costs.jsonl"
	lockWait               = 10 * time.Second
)

// pollEvery is the admission loop period.
var pollEvery = 2 * time.Second

// hostFn samples the host; tests replace it.
var hostFn = Host

// runningDirFn resolves the running directory; tests replace it.
var runningDirFn = RunningDir

// nowFn is the clock; tests may replace it.
var nowFn = time.Now

// Sample is one reading of the host. Every unknown value is -1.
type Sample struct {
	Cores          int
	Load1          float64
	MemTotalKB     int64
	MemAvailableKB int64
	CPUPressure10  float64
	MemPressure10  float64
}

// Cost is what a command costs, learned from history.
type Cost struct {
	Signature   string
	PeakRSSKB   int64
	CPUSeconds  float64
	WallSeconds float64
	Runs        int
}

// Running is one admitted job, kept as a file in the running directory.
type Running struct {
	PID         int       `json:"pid"`
	Start       string    `json:"start"`
	JobID       string    `json:"job_id"`
	ReservedKB  int64     `json:"reserved_kb"`
	CoresNeeded float64   `json:"cores_needed"`
	Unknown     bool      `json:"unknown"`
	Admitted    time.Time `json:"admitted"`
}

// Limits are the thresholds Decide applies.
type Limits struct {
	Floor          int64
	MaxCPUPressure float64
}

// neverFits reports whether c can not fit on the host even when it is idle.
func neverFits(s Sample, c *Cost, l Limits) bool {
	return c != nil && s.MemTotalKB > 0 && float64(c.PeakRSSKB)*rssMargin+float64(l.Floor) > float64(s.MemTotalKB)
}

func gbText(kb float64) string { return fmt.Sprintf("%.1f GB", kb/kbPerGB) }

// Decide reports whether a job of cost c may start now, and when not, why.
func Decide(s Sample, c *Cost, run []Running, l Limits) (bool, string) {
	for _, r := range run {
		if r.Unknown {
			return false, "waiting for an unknown-cost job to finish"
		}
	}
	alone := c == nil || neverFits(s, c, l)
	if alone && len(run) > 0 {
		return false, "unknown cost, running alone"
	}
	now := nowFn()
	var reservedKB int64
	var reservedCores float64
	for _, r := range run {
		if now.Sub(r.Admitted) < reserveWindow {
			reservedKB += r.ReservedKB
			reservedCores += r.CoresNeeded
		}
	}
	// An unknown or never-fitting job needs nothing beyond the floor, but
	// the floor and the pressure checks still apply to it.
	var need float64
	if !alone {
		need = float64(c.PeakRSSKB) * rssMargin
	}
	if s.MemAvailableKB >= 0 {
		free := float64(s.MemAvailableKB-reservedKB) - float64(l.Floor)
		if free-need <= 0 {
			return false, fmt.Sprintf("need %s, have %s free above the %s floor",
				gbText(need), gbText(math.Max(free, 0)), gbText(float64(l.Floor)))
		}
	}
	if s.MemPressure10 >= memPressureLimit {
		return false, fmt.Sprintf("memory pressure %.0f%% >= %.0f%%", s.MemPressure10, memPressureLimit)
	}
	if alone {
		return true, ""
	}
	cores := coresNeeded(c)
	// Pressure lags about reserveWindow, so admitted jobs' cores count under
	// PSI as well: queued jobs never start in a burst. A lone job larger than
	// the host still runs (nothing reserved).
	if s.Cores > 0 && reservedCores > 0 && reservedCores+cores > float64(s.Cores) {
		return false, fmt.Sprintf("%.1f cores reserved + %.1f needed > %d cores", reservedCores, cores, s.Cores)
	}
	switch {
	case s.CPUPressure10 >= 0:
		if s.CPUPressure10 >= l.MaxCPUPressure {
			return false, fmt.Sprintf("cpu pressure %.0f%% >= %.0f%%", s.CPUPressure10, l.MaxCPUPressure)
		}
	case s.Load1 >= 0 && s.Cores > 0:
		if s.Load1+reservedCores+cores > float64(s.Cores) {
			return false, fmt.Sprintf("load %.1f + %.1f reserved + %.1f needed > %d cores", s.Load1, reservedCores, cores, s.Cores)
		}
	}
	return true, ""
}

func coresNeeded(c *Cost) float64 {
	if c.WallSeconds <= 0 {
		return 1
	}
	return math.Max(1, c.CPUSeconds/c.WallSeconds)
}

// Floor is the memory (KB) that must stay free: above the out-of-memory
// killer's threshold when earlyoom runs, else the larger of 1 GB and 10% of
// RAM. Under a cgroup limit MemTotalKB is the limit, while earlyoom's
// percentage applies to host RAM; that case is rare and not corrected.
func Floor(s Sample) int64 { return floorAt("/", s) }

func floorAt(root string, s Sample) int64 {
	if s.MemTotalKB <= 0 {
		return kbPerGB
	}
	if th, ok := earlyoomThreshold(root); ok {
		kb := int64(-1)
		if th.percent >= 0 {
			kb = int64(th.percent / 100 * float64(s.MemTotalKB))
		}
		if th.sizeKB >= 0 && (kb < 0 || th.sizeKB < kb) {
			kb = th.sizeKB // the lower threshold applies
		}
		return kb + earlyoomHeadroomKB
	}
	return max(kbPerGB, s.MemTotalKB/10)
}

// threshold is earlyoom's memory limit: percent of RAM (-m) and/or KiB (-M);
// -1 means that option is absent.
type threshold struct {
	percent float64
	sizeKB  int64
}

// earlyoomThreshold finds a running earlyoom through <root>/proc/*/comm (read
// only) and returns its -m and -M settings, or the default percentage when it
// sets neither.
func earlyoomThreshold(root string) (threshold, bool) {
	dirs, _ := filepath.Glob(filepath.Join(root, "proc", "[0-9]*"))
	for _, d := range dirs {
		comm, err := os.ReadFile(filepath.Join(d, "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "earlyoom" {
			continue
		}
		cmd, _ := os.ReadFile(filepath.Join(d, "cmdline"))
		args := strings.Split(string(cmd), "\x00")
		th := threshold{percent: -1, sizeKB: -1}
		for i, a := range args {
			flag, ok := "", false
			if len(a) >= 2 && (a[:2] == "-m" || a[:2] == "-M") {
				flag, ok = a[:2], true
			}
			if !ok {
				continue
			}
			val := a[2:]
			if val == "" && i+1 < len(args) {
				val = args[i+1]
			}
			v, ok := leadingNumber(val)
			if !ok {
				continue
			}
			if flag == "-m" && th.percent < 0 {
				th.percent = v
			} else if flag == "-M" && th.sizeKB < 0 {
				th.sizeKB = int64(v)
			}
		}
		if th.percent < 0 && th.sizeKB < 0 {
			th.percent = earlyoomDefaultPercent
		}
		return th, true
	}
	return threshold{}, false
}

// leadingNumber parses the number at the start of s ("15,10" gives 15).
func leadingNumber(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.') {
		end++
	}
	v, err := strconv.ParseFloat(s[:end], 64)
	return v, err == nil
}

// LimitsFor builds the admission Limits for a host sample from the [machine]
// overrides in m. Task 14 uses it so the printed workers match admission.
func LimitsFor(s Sample, m config.Machine) Limits {
	return limitsFrom(s, m.MinFreeMB, m.MaxCPUPressure, "/")
}

// limitsFrom builds Limits from a sample and the optional [machine] overrides.
func limitsFrom(s Sample, minFreeMB *int, maxCPUPressure *float64, root string) Limits {
	l := Limits{Floor: floorAt(root, s), MaxCPUPressure: defaultMaxCPUPressure}
	if minFreeMB != nil {
		l.Floor = int64(*minFreeMB) * 1024
	}
	if maxCPUPressure != nil {
		l.MaxCPUPressure = *maxCPUPressure
	}
	return l
}

// Workers is the worker count an agent should give the stack's test runner.
func Workers(s Sample, l Limits) int {
	n := int(math.Floor(float64(s.Cores) - math.Max(s.Load1, 0)))
	if s.MemAvailableKB >= 0 {
		n = min(n, int((s.MemAvailableKB-l.Floor)/kbPerGB))
	}
	return max(1, n)
}

// RunningDir returns the host-wide directory of admitted jobs, creating it.
func RunningDir() (string, error) {
	var dir string
	if runtime.GOOS == "windows" {
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			return "", errors.New("admit: LOCALAPPDATA is not set")
		}
		dir = filepath.Join(base, "spindle", "running")
	} else {
		dir = filepath.Join("/tmp", fmt.Sprintf("spindle-%d", os.Getuid()), "running")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("admit: create %s: %w", dir, err)
	}
	return dir, nil
}

// costLine is one line of costs.jsonl.
type costLine struct {
	Signature   string    `json:"signature"`
	Family      string    `json:"family"`
	PeakRSSKB   int64     `json:"peak_rss_kb"`
	CPUSeconds  float64   `json:"cpu_seconds"`
	WallSeconds float64   `json:"wall_seconds"`
	Time        time.Time `json:"time"`
	// Killed marks a run the system killed (out-of-memory kill or an external
	// SIGKILL or SIGTERM): PeakRSSKB is then a lower bound (at least the
	// cap for a scope kill), so the family learns it needs more. Its CPU and
	// wall seconds are truncated and stay out of the medians.
	Killed bool `json:"killed,omitempty"`
}

// Record appends the measured cost of job j to <histDir>/costs.jsonl. A job
// that never ran or did not finish normally is skipped.
func Record(histDir string, j *jobs.Job) error {
	if j.PID == 0 || j.Stopped || j.ChildStarted == nil || j.ExitCode == nil {
		return nil
	}
	// A killed run is the best evidence of a cost: the job needed at least
	// what it used, and at least its cap after a scope kill.
	code := *j.ExitCode
	killed := j.OOMKilled || jobs.ExternalKill(code)
	// The total counts the nested jobs the job started: they run in its
	// reservation.
	peak := max(j.PeakRSSKB, j.PeakTotalRSSKB)
	if j.OOMKilled {
		peak = max(peak, j.MemoryMaxKB)
	} else if code == jobs.ExitAdmitDenied || code == jobs.ExitNotFound {
		return nil
	}
	// A zero peak is not a measurement (some hosts report none).
	if peak <= 0 {
		return nil
	}
	wall := 0.0
	if j.Ended != nil {
		wall = j.Ended.Sub(*j.ChildStarted).Seconds()
	}
	b, err := json.Marshal(costLine{
		Signature: j.Signature, Family: Family(j.Argv), PeakRSSKB: peak,
		CPUSeconds: j.CPUSeconds, WallSeconds: wall, Time: nowFn(), Killed: killed,
	})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(histDir, costsFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("admit: record cost: %w", err)
	}
	_, werr := f.Write(append(b, '\n'))
	return errors.Join(werr, f.Close())
}

// Costs folds <histDir>/costs.jsonl per signature and per family: the max peak
// memory of the last five runs and the median CPU and wall seconds of them.
// Malformed lines are skipped; a missing file is empty.
func Costs(histDir string) (exact, family map[string]Cost, err error) {
	exact, family = map[string]Cost{}, map[string]Cost{}
	f, err := os.Open(filepath.Join(histDir, costsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return exact, family, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("admit: read costs: %w", err)
	}
	defer f.Close()
	bySig, byFam := map[string][]costLine{}, map[string][]costLine{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var l costLine
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Signature == "" {
			continue
		}
		bySig[l.Signature] = append(bySig[l.Signature], l)
		if l.Family != "" {
			byFam[l.Family] = append(byFam[l.Family], l)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("admit: read costs: %w", err)
	}
	for k, v := range bySig {
		exact[k] = fold(k, v)
	}
	for k, v := range byFam {
		family[k] = foldFamily(k, v)
	}
	return exact, family, nil
}

func fold(name string, lines []costLine) Cost {
	if len(lines) > historyRuns {
		lines = lines[len(lines)-historyRuns:]
	}
	c := Cost{Signature: name, Runs: len(lines)}
	var cpu, wall []float64
	for _, l := range lines {
		c.PeakRSSKB = max(c.PeakRSSKB, l.PeakRSSKB)
		if l.Killed {
			continue
		}
		cpu = append(cpu, l.CPUSeconds)
		wall = append(wall, l.WallSeconds)
	}
	c.CPUSeconds, c.WallSeconds = median(cpu), median(wall)
	return c
}

// foldFamily folds the last familyLines lines of a family: per signature as
// fold does, then the largest peak memory, with the CPU shape of the
// signature that uses the most cores per second. A heavy member stays known
// until familyLines newer lines push it out.
func foldFamily(name string, lines []costLine) Cost {
	if len(lines) > familyLines {
		lines = lines[len(lines)-familyLines:]
	}
	bySig := map[string][]costLine{}
	for _, l := range lines {
		bySig[l.Signature] = append(bySig[l.Signature], l)
	}
	out := Cost{Signature: name}
	best := -1.0
	for sig, ls := range bySig {
		c := fold(sig, ls)
		out.Runs += c.Runs
		out.PeakRSSKB = max(out.PeakRSSKB, c.PeakRSSKB)
		ratio := 0.0
		if c.WallSeconds > 0 {
			ratio = c.CPUSeconds / c.WallSeconds
		}
		if ratio > best {
			best, out.CPUSeconds, out.WallSeconds = ratio, c.CPUSeconds, c.WallSeconds
		}
	}
	return out
}

func median(v []float64) float64 {
	sort.Float64s(v)
	n := len(v)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}

// listRunning reads the running files in runDir and deletes the dead ones: a
// pid that is gone, or whose start token differs (the pid was reused).
func listRunning(runDir string) ([]Running, error) {
	entries, err := os.ReadDir(runDir)
	if err != nil {
		return nil, fmt.Errorf("admit: read %s: %w", runDir, err)
	}
	var out []Running
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		path := filepath.Join(runDir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var r Running
		if json.Unmarshal(b, &r) != nil || !jobs.PIDAlive(r.PID, r.Start) {
			os.Remove(path)
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func runningPath(runDir string, id string) string {
	return filepath.Join(runDir, fmt.Sprintf("%d-%s", os.Getpid(), id))
}

func logLine(j *jobs.Job, format string, args ...any) {
	f, err := os.OpenFile(j.Log, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "spindle: admit: "+format+"\n", args...)
}

// lookupCost finds the exact cost of j, else its family's, else nil. A history
// read error is logged and yields nil.
func lookupCost(histDir string, j *jobs.Job) *Cost {
	if histDir == "" {
		return nil
	}
	exact, fam, err := Costs(histDir)
	if err != nil {
		logLine(j, "costs: %v; treating the cost as unknown", err)
		return nil
	}
	if c, ok := exact[j.Signature]; ok {
		return &c
	}
	if name := Family(j.Argv); name != "" {
		if c, ok := fam[name]; ok {
			return &c
		}
	}
	return nil
}

// Grant is what Wait admitted: the cost the decision used (nil when the
// command and its family have no history), the host sample it saw and the
// limits it applied. Granted is false when the admission layer was broken and
// the job starts without admission.
type Grant struct {
	Cost    *Cost
	Sample  Sample
	Limits  Limits
	Granted bool
}

// Wait blocks until the machine has headroom for job j, then records j in
// runDir and returns the Grant. It returns ctx's error when ctx ends, and
// context.Canceled when the job is marked stopped. It never gives up on its
// own.
func Wait(ctx context.Context, histDir, runDir string, j *jobs.Job, l Limits) (Grant, error) {
	lastReason := ""
	for {
		if err := ctx.Err(); err != nil {
			return Grant{}, err
		}
		if rec, err := jobs.Get(filepath.Dir(j.Log), j.ID); err == nil && rec.Stopped {
			return Grant{}, context.Canceled
		}
		g, reason, err := tryAdmit(histDir, runDir, j, l)
		if err != nil {
			// A broken admission layer never denies a job.
			logLine(j, "%v; starting without admission", err)
			return Grant{}, nil
		}
		if g.Granted {
			return g, nil
		}
		if reason != lastReason {
			if err := jobs.SetQueueReason(j, reason); err != nil {
				logLine(j, "queue reason: %v", err)
			} else {
				lastReason = reason
			}
		}
		select {
		case <-ctx.Done():
			return Grant{}, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// tryAdmit makes one atomic admission attempt under the host lock. A denial
// returns a zero Grant and the reason.
func tryAdmit(histDir, runDir string, j *jobs.Job, l Limits) (Grant, string, error) {
	unlock, err := flock.Lock(filepath.Join(runDir, ".lock"), lockWait)
	if err != nil {
		return Grant{}, "", err
	}
	defer unlock()
	run, err := listRunning(runDir)
	if err != nil {
		return Grant{}, "", err
	}
	s, err := hostFn()
	if err != nil {
		logLine(j, "host: %v", err)
	}
	c := lookupCost(histDir, j)
	if ok, reason := Decide(s, c, run, l); !ok {
		return Grant{}, reason, nil
	}
	r := Running{PID: os.Getpid(), Start: jobs.ProcStart(os.Getpid()), JobID: j.ID, Unknown: c == nil || neverFits(s, c, l), Admitted: nowFn()}
	if c != nil {
		r.ReservedKB = int64(float64(c.PeakRSSKB) * rssMargin)
		r.CoresNeeded = coresNeeded(c)
	}
	b, err := json.Marshal(r)
	if err != nil {
		return Grant{}, "", err
	}
	if err := os.WriteFile(runningPath(runDir, j.ID), b, 0o600); err != nil {
		return Grant{}, "", fmt.Errorf("admit: write running file: %w", err)
	}
	return Grant{Cost: c, Sample: s, Limits: l, Granted: true}, "", nil
}

const (
	// capMarginFactor and capMarginKB size the cap above a learned peak: the
	// larger of 1.5x and +512 MB.
	capMarginFactor = 1.5
	capMarginKB     = 512 * 1024
)

// memoryCapKB is the scope's memory cap for a job admitted with cost c:
// max(1.5 x peak, peak + 512 MB), clamped to total memory minus the floor.
// A command with no history, and one that never fits, gets the clamp itself.
// The clamp uses total memory: admission, not the cap, protects the memory
// that is free now. It is 0 (no cap) when total memory is unknown.
func memoryCapKB(s Sample, c *Cost, l Limits) int64 {
	if s.MemTotalKB <= 0 {
		return 0
	}
	clamp := s.MemTotalKB - l.Floor
	if clamp <= 0 {
		return 0
	}
	if c == nil || neverFits(s, c, l) {
		return clamp
	}
	peak := float64(c.PeakRSSKB)
	return min(int64(math.Max(peak*capMarginFactor, peak+capMarginKB)), clamp)
}

// scopeMode maps [machine] systemd_scope to the jobs scope mode.
func scopeMode(systemdScope *bool) string {
	switch {
	case systemdScope == nil:
		return "auto"
	case *systemdScope:
		return "on"
	}
	return "off"
}

// insideAliveJob reports whether j was started inside the process tree of an
// alive, running spindle job of the same run (Job.Parent, "<job id>@<run
// token>", recorded by jobs.Start for a verified ancestor only; the environment is
// never consulted, since it can be stale or forged).
// Such a job runs in its parent's reservation: queueing it behind its own
// parent would deadlock.
func insideAliveJob(j *jobs.Job) bool {
	id, run, _ := strings.Cut(j.Parent, "@")
	if id == "" || run == "" || id == j.ID {
		return false
	}
	rec, err := jobs.Get(filepath.Dir(j.Log), id)
	return err == nil && jobs.Alive(rec) && rec.PID != 0 && rec.Run == run
}

// Install sets the jobs admission and exit hooks.
func Install() {
	jobs.Admit = admitJob
	jobs.OnExit = onExit
}

func admitJob(ctx context.Context, j *jobs.Job) error {
	histDir, err := workspace.HistoryPath(j.Dir)
	if err != nil {
		logLine(j, "history: %v; treating the cost as unknown", err)
		histDir = ""
	}
	var machine config.Machine
	if repo, err := gitx.Open(j.Dir); err != nil {
		logLine(j, "config: %v; using defaults", err)
	} else if cfg, _, err := config.Load(repo.Root); err != nil {
		logLine(j, "config: %v; using defaults", err)
	} else {
		machine = cfg.Machine
	}
	s, _ := hostFn()
	l := LimitsFor(s, machine)
	// The scope never depends on admission succeeding: when the admission
	// layer fails open, the job still runs in its scope, capped by the host
	// floor alone.
	j.ScopeMode = scopeMode(machine.SystemdScope)
	j.MemoryMaxKB = memoryCapKB(s, nil, l)
	runDir, err := runningDirFn()
	if err != nil {
		logLine(j, "%v; starting without admission", err)
		return nil
	}
	var g Grant
	if insideAliveJob(j) {
		g = Grant{Cost: lookupCost(histDir, j), Sample: s, Limits: l, Granted: true}
	} else if g, err = Wait(ctx, histDir, runDir, j, l); err != nil {
		return err
	}
	if g.Granted {
		j.MemoryMaxKB = memoryCapKB(g.Sample, g.Cost, g.Limits)
	}
	return nil
}

func onExit(j *jobs.Job) {
	if dir, err := workspace.HistoryDir(j.Dir); err != nil {
		logLine(j, "history: %v", err)
	} else if err := Record(dir, j); err != nil {
		logLine(j, "%v", err)
	}
	if runDir, err := runningDirFn(); err == nil {
		os.Remove(runningPath(runDir, j.ID))
	}
}
