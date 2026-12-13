package metrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/workspace"
)

const runsDir = "runs"

// RunSummary is the compact record of one finished run, written at finish.
type RunSummary struct {
	Run      string    `json:"run"`
	Label    string    `json:"label"`
	Mode     string    `json:"mode"`
	PlanPath string    `json:"plan_path"`
	Branch   string    `json:"branch"`
	Outcome  string    `json:"outcome"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`

	Tasks       int `json:"tasks"`
	Steps       int `json:"steps"`
	FixRounds   int `json:"fix_rounds"`
	Escalations int `json:"escalations"`

	InputTokens  int      `json:"input_tokens"`
	OutputTokens int      `json:"output_tokens"`
	TotalTokens  int      `json:"total_tokens"`
	CostUSD      *float64 `json:"cost_usd"`
}

// WriteRunSummary writes <history>/runs/<run-id>.json atomically: it writes a
// temp file in the same directory, syncs it, then renames it over the target.
func WriteRunSummary(repoRoot string, s RunSummary) error {
	if s.Run == "" || s.Run == "." || s.Run == ".." ||
		strings.ContainsAny(s.Run, `/\`) {
		return fmt.Errorf("metrics: invalid run id %q", s.Run)
	}
	hist, err := workspace.HistoryDir(repoRoot)
	if err != nil {
		return fmt.Errorf("metrics: history dir: %w", err)
	}
	dir := filepath.Join(hist, runsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("metrics: create %s: %w", runsDir, err)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("metrics: encode summary: %w", err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".summary-*.tmp")
	if err != nil {
		return fmt.Errorf("metrics: temp summary: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("metrics: write summary: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("metrics: sync summary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("metrics: close summary: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, s.Run+".json")); err != nil {
		cleanup()
		return fmt.Errorf("metrics: rename summary: %w", err)
	}
	return nil
}

// ReadRunSummaries returns every readable run summary in name order, which is
// the run id's date order. A file that does not parse is skipped and counted
// in the int, so one damaged file does not block the rest. A missing history
// dir or runs directory is empty; reading never creates directories.
func ReadRunSummaries(repoRoot string) ([]RunSummary, int, error) {
	hist, ok, err := readableHistory(repoRoot)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, nil
	}
	dir := filepath.Join(hist, runsDir)
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("metrics: list %s: %w", runsDir, err)
	}
	var (
		out       []RunSummary
		malformed int
	)
	for _, ent := range ents {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, 0, fmt.Errorf("metrics: read %s: %w", name, err)
		}
		var s RunSummary
		if err := json.Unmarshal(raw, &s); err != nil {
			malformed++
			continue
		}
		out = append(out, s)
	}
	return out, malformed, nil
}
