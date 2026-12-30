// Package metrics records one JSON line per finished step in the repo's
// history and reads it back. Field names follow the OpenTelemetry GenAI
// semantic conventions where they apply.
package metrics

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/workspace"
)

const (
	entriesFile = "metrics.jsonl"
)

// Schema marks the field names of an entry. It names the OpenTelemetry GenAI
// semantic-conventions release (v1.45.0) that the gen_ai.* names were checked
// against; those attributes are Development stability there.
const Schema = "otel-genai-semconv-1.45.0"

// Entry is one finished step. Token counts are pointers so that a missing
// count is recorded as null rather than zero.
type Entry struct {
	Schema string         `json:"schema"`
	Run    string         `json:"run"`
	Label  string         `json:"label"`
	Mode   string         `json:"mode"`
	Step   string         `json:"step"`
	Kind   model.StepKind `json:"kind"`
	Role   model.Role     `json:"gen_ai.agent.name"`
	Task   model.TaskID   `json:"task"`
	Model  string         `json:"gen_ai.request.model"`
	Tier   int            `json:"tier"`
	Round  int            `json:"round"`
	Status model.Status   `json:"status"`
	// Risk holds the leaf's risk tags, filled by the engine for task steps.
	Risk []string `json:"risk,omitempty"`

	InputTokens  *int     `json:"gen_ai.usage.input_tokens"`
	OutputTokens *int     `json:"gen_ai.usage.output_tokens"`
	TotalTokens  *int     `json:"total_tokens"`
	CostUSD      *float64 `json:"cost_usd"`
	// CostEstimated is true when the cost was priced from a total-only count.
	CostEstimated bool `json:"cost_estimated"`

	// Dispatched is when the harness dispatched the step's agent; zero for a
	// step that was never dispatched.
	Dispatched time.Time `json:"dispatched,omitzero"`
	Started    time.Time `json:"started"`
	Ended      time.Time `json:"ended"`
	DurationS  float64   `json:"duration_s"`
	// Unmeasured is true for an agent step that reported no token count.
	Unmeasured bool `json:"unmeasured"`
}

// Record derives duration, totals and cost for e, then appends it to
// <history>/metrics.jsonl in the main checkout. prices is keyed by model name;
// a model with no price gets a nil CostUSD.
func Record(repoRoot string, e Entry, prices map[string]model.Price) error {
	hist, err := workspace.HistoryDir(repoRoot)
	if err != nil {
		return fmt.Errorf("metrics: history dir: %w", err)
	}

	e.Schema = Schema
	e.DurationS = e.Ended.Sub(e.Started).Seconds()
	e.CostUSD = nil
	e.CostEstimated = false

	price, priced := prices[e.Model]
	switch {
	case e.InputTokens != nil && e.OutputTokens != nil:
		total := *e.InputTokens + *e.OutputTokens
		e.TotalTokens = &total
		if priced {
			cost := float64(*e.InputTokens)/1e6*price.Input +
				float64(*e.OutputTokens)/1e6*price.Output
			e.CostUSD = &cost
		}
	case e.InputTokens != nil || e.OutputTokens != nil:
		// One-sided split: the known side stands as the total (unless the
		// caller gave a total), and the step is unmeasured. No cost is priced,
		// because a cost needs both sides.
		if e.TotalTokens == nil {
			known := e.InputTokens
			if known == nil {
				known = e.OutputTokens
			}
			v := *known
			e.TotalTokens = &v
		}
		e.Unmeasured = true
	case e.TotalTokens != nil:
		if priced {
			cost := float64(*e.TotalTokens) / 1e6 * price.Input
			e.CostUSD = &cost
			e.CostEstimated = true
		}
	}

	e.Unmeasured = e.Unmeasured ||
		(e.Kind == model.StepKindAgent && e.InputTokens == nil &&
			e.OutputTokens == nil && e.TotalTokens == nil)

	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("metrics: encode entry: %w", err)
	}
	line = append(line, '\n')

	// One write call on an O_APPEND descriptor keeps concurrent lines whole.
	f, err := os.OpenFile(filepath.Join(hist, entriesFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("metrics: open %s: %w", entriesFile, err)
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("metrics: append %s: %w", entriesFile, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("metrics: close %s: %w", entriesFile, err)
	}
	return nil
}

// readableHistory returns the main checkout's history dir without creating
// it. ok is false when the dir does not exist yet. Writes go through
// workspace.HistoryDir, which creates it.
func readableHistory(repoRoot string) (dir string, ok bool, err error) {
	dir, err = workspace.HistoryPath(repoRoot)
	if err != nil {
		return "", false, fmt.Errorf("metrics: history dir: %w", err)
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return dir, false, nil
	} else if err != nil {
		return "", false, fmt.Errorf("metrics: stat history: %w", err)
	}
	return dir, true, nil
}

// ReadAll returns every entry in the main checkout's history. The int counts
// malformed lines, which are skipped. A missing history dir or file is an
// empty history; reading never creates directories.
func ReadAll(repoRoot string) ([]Entry, int, error) {
	hist, ok, err := readableHistory(repoRoot)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, nil
	}
	f, err := os.Open(filepath.Join(hist, entriesFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("metrics: open %s: %w", entriesFile, err)
	}
	defer f.Close()

	var (
		entries   []Entry
		malformed int
	)
	r := bufio.NewReader(f)
	for {
		line, readErr := r.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var e Entry
			if err := json.Unmarshal(trimmed, &e); err != nil {
				malformed++
			} else {
				entries = append(entries, e)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, 0, fmt.Errorf("metrics: read %s: %w", entriesFile, readErr)
		}
	}
	return entries, malformed, nil
}
