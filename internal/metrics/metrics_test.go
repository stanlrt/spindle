package metrics

import (
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }

func TestRecordAndReadPricingModes(t *testing.T) {
	storeDir := t.TempDir()
	prices := map[string]Price{
		"model-a": {Input: 3.0, Output: 15.0},
		"model-b": {Input: 2.0, Output: 8.0},
	}
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	// 1. Harness-reported cost is preserved even when prices[model] exists.
	if err := Record(storeDir, Entry{
		Task:         "t1",
		Attempt:      1,
		Role:         "builder",
		Harness:      "claude-code",
		Model:        "model-a",
		Status:       "finished",
		InputTokens:  intPtr(100_000),
		OutputTokens: intPtr(10_000),
		CostUSD:      floatPtr(0.99),
		Started:      t0,
		Ended:        t0.Add(30 * time.Second),
	}, prices); err != nil {
		t.Fatalf("Record direct cost: %v", err)
	}

	// 2. Priced from [prices.<model>] with exact input+output tokens.
	if err := Record(storeDir, Entry{
		Task:         "t1",
		Attempt:      1,
		Role:         "reviewer",
		Harness:      "codex",
		Model:        "model-b",
		Status:       "finished",
		InputTokens:  intPtr(500_000),
		OutputTokens: intPtr(100_000),
		Started:      t0.Add(30 * time.Second),
		Ended:        t0.Add(45 * time.Second),
	}, prices); err != nil {
		t.Fatalf("Record computed cost: %v", err)
	}

	// 3. Total-only tokens priced as estimated.
	if err := Record(storeDir, Entry{
		Task:        "t2",
		Attempt:     1,
		Role:        "builder",
		Harness:     "agy",
		Model:       "model-a",
		Status:      "finished",
		TotalTokens: intPtr(200_000),
		Started:     t0,
		Ended:       t0.Add(10 * time.Second),
	}, prices); err != nil {
		t.Fatalf("Record total-only cost: %v", err)
	}

	// 4. Unpriced model leaves CostUSD nil.
	if err := Record(storeDir, Entry{
		Task:         "t2",
		Attempt:      2,
		Role:         "builder",
		Harness:      "codex",
		Model:        "model-unknown",
		Status:       "stopped",
		InputTokens:  intPtr(50_000),
		OutputTokens: intPtr(5_000),
		Started:      t0,
		Ended:        t0.Add(5 * time.Second),
	}, prices); err != nil {
		t.Fatalf("Record unpriced: %v", err)
	}

	// 5. Missing token counts sets Unmeasured=true and CostUSD=nil.
	if err := Record(storeDir, Entry{
		Task:    "t3",
		Attempt: 1,
		Role:    "builder",
		Harness: "agy",
		Model:   "model-a",
		Status:  "failed",
		Started: t0,
		Ended:   t0.Add(2 * time.Second),
	}, prices); err != nil {
		t.Fatalf("Record unmeasured: %v", err)
	}

	entries, err := Read(storeDir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(entries) != 5 {
		t.Fatalf("len(entries) = %d, want 5", len(entries))
	}

	if entries[0].Schema != Schema {
		t.Errorf("Schema = %q, want %q", entries[0].Schema, Schema)
	}
	if entries[0].CostUSD == nil || math.Abs(*entries[0].CostUSD-0.99) > 1e-9 {
		t.Errorf("entry[0].CostUSD = %v, want 0.99", entries[0].CostUSD)
	}
	if entries[0].TotalTokens == nil || *entries[0].TotalTokens != 110_000 {
		t.Errorf("entry[0].TotalTokens = %v, want 110000", entries[0].TotalTokens)
	}
	if entries[0].DurationS != 30 {
		t.Errorf("entry[0].DurationS = %v, want 30", entries[0].DurationS)
	}

	// 500k/1M*2.0 + 100k/1M*8.0 = 1.0 + 0.8 = 1.8
	if entries[1].CostUSD == nil || math.Abs(*entries[1].CostUSD-1.8) > 1e-9 {
		t.Errorf("entry[1].CostUSD = %v, want 1.8", entries[1].CostUSD)
	}
	if entries[1].CostEstimated {
		t.Errorf("entry[1].CostEstimated = true, want false")
	}

	// 200k/1M*3.0 = 0.6 estimated
	if entries[2].CostUSD == nil || math.Abs(*entries[2].CostUSD-0.6) > 1e-9 {
		t.Errorf("entry[2].CostUSD = %v, want 0.6", entries[2].CostUSD)
	}
	if !entries[2].CostEstimated {
		t.Errorf("entry[2].CostEstimated = false, want true")
	}

	if entries[3].CostUSD != nil {
		t.Errorf("entry[3].CostUSD = %v, want nil for unpriced model", *entries[3].CostUSD)
	}
	if !entries[4].Unmeasured || entries[4].CostUSD != nil {
		t.Errorf("entry[4] Unmeasured=%v CostUSD=%v, want true and nil", entries[4].Unmeasured, entries[4].CostUSD)
	}

	sum := Summarize(entries)
	wantCost := 0.99 + 1.8 + 0.6
	if sum.CostUSD == nil || math.Abs(*sum.CostUSD-wantCost) > 1e-9 {
		t.Errorf("sum.CostUSD = %v, want %v", sum.CostUSD, wantCost)
	}
	if !sum.CostEstimated {
		t.Errorf("sum.CostEstimated = false, want true")
	}
	if !sum.CostPartial {
		t.Errorf("sum.CostPartial = false, want true")
	}
	if sum.Unmeasured != 1 {
		t.Errorf("sum.Unmeasured = %d, want 1", sum.Unmeasured)
	}
	if got := sum.ByTask["t1"]; got.Entries != 2 || got.CostPartial {
		t.Errorf("ByTask[t1] = %+v, want 2 entries and CostPartial=false", got)
	}
	if got := sum.ByTask["t2"]; got.Entries != 2 || !got.CostPartial || !got.CostEstimated {
		t.Errorf("ByTask[t2] = %+v, want 2 entries, CostPartial=true, CostEstimated=true", got)
	}
	if got := sum.ByTask["t3"]; got.CostUSD != nil || !got.CostPartial {
		t.Errorf("ByTask[t3] = %+v, want nil CostUSD and CostPartial=true", got)
	}
	if got := sum.ByRole["reviewer"]; got.Entries != 1 || got.TotalTokens != 600_000 {
		t.Errorf("ByRole[reviewer] = %+v, want 1 entry, 600000 tokens", got)
	}
}

func TestReadMissingAndMalformed(t *testing.T) {
	storeDir := t.TempDir()
	entries, err := Read(storeDir)
	if err != nil {
		t.Fatalf("Read missing: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("Read missing = %d entries, want 0", len(entries))
	}

	if err := os.WriteFile(Path(storeDir), []byte("not-json\n{\"task\":\"t1\",\"total_tokens\":10}\n{bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err = Read(storeDir)
	if err != nil {
		t.Fatalf("Read with malformed lines: %v", err)
	}
	if len(entries) != 1 || entries[0].Task != "t1" {
		t.Fatalf("entries = %+v, want 1 valid entry for t1", entries)
	}
}

func TestRecordConcurrentAppend(t *testing.T) {
	storeDir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = Record(storeDir, Entry{
				Task:        "t1",
				Attempt:     idx + 1,
				Role:        "builder",
				Harness:     "codex",
				Model:       "model-a",
				TotalTokens: intPtr(100),
			}, nil)
		}(i)
	}
	wg.Wait()

	entries, err := Read(storeDir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(entries) != 20 {
		t.Fatalf("len(entries) = %d, want 20", len(entries))
	}
}

func TestFormatCost(t *testing.T) {
	if got := FormatCost(nil, false, true); got != "n/a" {
		t.Errorf("FormatCost(nil) = %q, want n/a", got)
	}
	if got := FormatCost(floatPtr(1.24), false, false); got != "$1.24" {
		t.Errorf("FormatCost exact = %q, want $1.24", got)
	}
	if got := FormatCost(floatPtr(1.24), true, false); got != "$1.24~" {
		t.Errorf("FormatCost estimated = %q, want $1.24~", got)
	}
	if got := FormatCost(floatPtr(1.24), false, true); got != "$1.24+" {
		t.Errorf("FormatCost partial = %q, want $1.24+", got)
	}
}

func TestNoHardcodedModelNamesOrPersonalPaths(t *testing.T) {
	data, err := os.ReadFile("metrics.go")
	if err != nil {
		t.Fatalf("ReadFile(metrics.go): %v", err)
	}
	src := strings.ToLower(string(data))
	for _, forbidden := range []string{
		"/users/",
		"/home/",
		"claude-",
		"gpt-",
		"gemini-",
		"o1-",
		"o3-",
		"o4-",
	} {
		if strings.Contains(src, forbidden) {
			t.Errorf("metrics.go contains forbidden literal %q", forbidden)
		}
	}
}
