// Package metrics records one OTel GenAI JSON line per finished builder or
// reviewer session into <storeDir>/metrics.jsonl and summarizes usage and USD
// cost without any hardcoded model names.
package metrics

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"
)

const entriesFile = "metrics.jsonl"

// Schema identifies the OpenTelemetry GenAI semantic conventions version used
// for the gen_ai.* JSON field names in Entry.
const Schema = "otel-genai-semconv-1.45.0"

// Price holds per-million-token USD pricing for a model configured under
// [prices.<model>] in .spindle.toml.
type Price struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// Entry is one recorded builder or reviewer session in metrics.jsonl.
// Token counts and CostUSD are pointers so missing/unpriced values serialize
// as JSON null rather than zero.
type Entry struct {
	Schema  string `json:"schema"`
	Task    string `json:"task"`
	Attempt int    `json:"attempt"`
	Role    string `json:"gen_ai.agent.name"`
	Harness string `json:"harness"`
	Model   string `json:"gen_ai.request.model"`
	Status  string `json:"status"`

	InputTokens   *int     `json:"gen_ai.usage.input_tokens"`
	OutputTokens  *int     `json:"gen_ai.usage.output_tokens"`
	TotalTokens   *int     `json:"total_tokens"`
	CostUSD       *float64 `json:"cost_usd"`
	CostEstimated bool     `json:"cost_estimated"`

	Started    time.Time `json:"started"`
	Ended      time.Time `json:"ended"`
	DurationS  float64   `json:"duration_s"`
	Unmeasured bool      `json:"unmeasured"`
}

// Breakdown holds aggregated token, cost, and duration totals for a slice of
// entries (either overall, per task, or per role).
type Breakdown struct {
	Entries       int      `json:"entries"`
	InputTokens   int      `json:"input_tokens"`
	OutputTokens  int      `json:"output_tokens"`
	TotalTokens   int      `json:"total_tokens"`
	CostUSD       *float64 `json:"cost_usd"`
	CostEstimated bool     `json:"cost_estimated"`
	CostPartial   bool     `json:"cost_partial"`
	DurationS     float64  `json:"duration_s"`
	Unmeasured    int      `json:"unmeasured"`
}

// Summary holds grand-total metrics alongside per-task and per-role breakdowns.
type Summary struct {
	Breakdown
	ByTask map[string]Breakdown `json:"by_task,omitempty"`
	ByRole map[string]Breakdown `json:"by_role,omitempty"`
}

// Path returns the path to metrics.jsonl inside storeDir.
func Path(storeDir string) string {
	return filepath.Join(storeDir, entriesFile)
}

// Record derives DurationS, TotalTokens, CostUSD, and Unmeasured for e, then
// atomically appends one JSON line to <storeDir>/metrics.jsonl.
//
// If e.CostUSD is already populated (harness-reported cost), it is preserved.
// Otherwise, if prices[e.Model] exists, CostUSD is computed from token counts
// (exact when both input and output tokens are present, or estimated from
// total tokens using the input rate). When unpriced, CostUSD stays nil.
func Record(storeDir string, e Entry, prices map[string]Price) error {
	if storeDir == "" {
		return errors.New("metrics: empty store dir")
	}
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		return fmt.Errorf("metrics: create store dir: %w", err)
	}

	e.Schema = Schema
	if !e.Started.IsZero() && !e.Ended.IsZero() {
		d := e.Ended.Sub(e.Started).Seconds()
		if d < 0 {
			d = 0
		}
		e.DurationS = d
	}

	// Sanitize harness-reported CostUSD if invalid.
	if e.CostUSD != nil && (math.IsNaN(*e.CostUSD) || math.IsInf(*e.CostUSD, 0) || *e.CostUSD < 0) {
		e.CostUSD = nil
	}
	hasDirectCost := e.CostUSD != nil
	if hasDirectCost {
		v := *e.CostUSD
		e.CostUSD = &v
		e.CostEstimated = false
	} else {
		e.CostEstimated = false
	}

	price, priced := prices[e.Model]
	switch {
	case e.InputTokens != nil && e.OutputTokens != nil:
		total := *e.InputTokens + *e.OutputTokens
		e.TotalTokens = &total
		if !hasDirectCost && priced {
			cost := float64(*e.InputTokens)/1e6*price.Input +
				float64(*e.OutputTokens)/1e6*price.Output
			e.CostUSD = &cost
		}
	case e.InputTokens != nil || e.OutputTokens != nil:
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
		if !hasDirectCost && priced {
			cost := float64(*e.TotalTokens) / 1e6 * price.Input
			e.CostUSD = &cost
			e.CostEstimated = true
		}
	default:
		e.Unmeasured = true
	}

	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("metrics: encode entry: %w", err)
	}
	line = append(line, '\n')

	// One write call on an O_APPEND descriptor keeps concurrent JSONL lines whole.
	f, err := os.OpenFile(Path(storeDir), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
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

// Read returns every valid entry from <storeDir>/metrics.jsonl. A missing
// store directory or file returns nil, nil without creating anything.
// Malformed JSONL lines are skipped fail-open so one damaged line never hides
// the rest of the ledger.
func Read(storeDir string) ([]Entry, error) {
	if storeDir == "" {
		return nil, nil
	}
	f, err := os.Open(Path(storeDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("metrics: open %s: %w", entriesFile, err)
	}
	defer f.Close()

	var out []Entry
	br := bufio.NewReader(f)
	for {
		chunk, rerr := br.ReadBytes('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return out, fmt.Errorf("metrics: read %s: %w", entriesFile, rerr)
		}
		line := bytes.TrimSpace(chunk)
		if len(line) > 0 {
			var e Entry
			if json.Unmarshal(line, &e) == nil {
				out = append(out, e)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
	}
	return out, nil
}

// Summarize aggregates entries into grand totals plus per-task and per-role
// breakdowns.
func Summarize(entries []Entry) Summary {
	s := Summary{
		ByTask: map[string]Breakdown{},
		ByRole: map[string]Breakdown{},
	}
	if len(entries) == 0 {
		return s
	}

	s.Breakdown = aggregateBreakdown(entries)

	byTask := map[string][]Entry{}
	byRole := map[string][]Entry{}
	for _, e := range entries {
		if e.Task != "" {
			byTask[e.Task] = append(byTask[e.Task], e)
		}
		if e.Role != "" {
			byRole[e.Role] = append(byRole[e.Role], e)
		}
	}
	for taskID, list := range byTask {
		s.ByTask[taskID] = aggregateBreakdown(list)
	}
	for role, list := range byRole {
		s.ByRole[role] = aggregateBreakdown(list)
	}
	return s
}

func aggregateBreakdown(entries []Entry) Breakdown {
	var (
		b       Breakdown
		costSum float64
		priced  int
		missing int
	)
	b.Entries = len(entries)
	for _, e := range entries {
		if e.InputTokens != nil {
			b.InputTokens += *e.InputTokens
		}
		if e.OutputTokens != nil {
			b.OutputTokens += *e.OutputTokens
		}
		if e.TotalTokens != nil {
			b.TotalTokens += *e.TotalTokens
		} else if e.InputTokens != nil || e.OutputTokens != nil {
			if e.InputTokens != nil {
				b.TotalTokens += *e.InputTokens
			}
			if e.OutputTokens != nil {
				b.TotalTokens += *e.OutputTokens
			}
		}
		b.DurationS += e.DurationS
		if e.Unmeasured {
			b.Unmeasured++
		}
		if e.CostEstimated {
			b.CostEstimated = true
		}
		if e.CostUSD != nil {
			costSum += *e.CostUSD
			priced++
		} else {
			missing++
		}
	}
	if priced > 0 {
		v := costSum
		b.CostUSD = &v
	}
	if missing > 0 {
		b.CostPartial = true
	}
	return b
}

// FormatCost renders a USD cost pointer with V1's suffix conventions:
// "$X.XX", "$X.XX~" (estimated), "$X.XX+" (partial), or "n/a" when nil.
func FormatCost(cost *float64, estimated, partial bool) string {
	if cost == nil {
		return "n/a"
	}
	suffix := ""
	if partial {
		suffix = "+"
	} else if estimated {
		suffix = "~"
	}
	return fmt.Sprintf("$%.2f%s", *cost, suffix)
}
