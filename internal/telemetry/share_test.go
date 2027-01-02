package telemetry

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestClassifyDiffBucket(t *testing.T) {
	cases := []struct {
		lines int
		want  string
	}{
		{-5, "xs"},
		{0, "xs"},
		{35, "xs"},
		{36, "s"},
		{150, "s"},
		{151, "m"},
		{400, "m"},
		{401, "l"},
		{1000, "l"},
		{1001, "xl"},
		{9999, "xl"},
	}
	for _, tc := range cases {
		if got := ClassifyDiffBucket(tc.lines); got != tc.want {
			t.Errorf("ClassifyDiffBucket(%d) = %q, want %q", tc.lines, got, tc.want)
		}
	}
}

func TestBuildSharePayloadEmpty(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	payload := BuildSharePayload(nil, nil, Options{}, now)
	if payload.Schema != ShareSchemaVersion {
		t.Fatalf("Schema = %d, want %d", payload.Schema, ShareSchemaVersion)
	}
	if !payload.GeneratedAt.Equal(now) {
		t.Fatalf("GeneratedAt = %v, want %v", payload.GeneratedAt, now)
	}
	if payload.Buckets == nil || len(payload.Buckets) != 0 {
		t.Fatalf("Buckets = %#v, want empty non-nil slice", payload.Buckets)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"buckets":[]`) {
		t.Fatalf("expected empty JSON array for buckets, got %s", raw)
	}
}

func TestBuildSharePayloadAggregatesAndStripsIdentifiers(t *testing.T) {
	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	yes := true
	no := false
	zero := 0
	two := 2

	// Plant sentinel identifying strings across every non-bucket field as well
	// as valid-looking slug and path/email strings directly in Harness, Vendor,
	// and WorkClass to verify zero leakage.
	sentinels := []string{
		"secret-acme-repo",
		"acme-private-harness",
		"acme-private-vendor",
		"acme-secret-workclass",
		"private-task-98765",
		"confidential-task-43210",
		"corp-custom-profile",
		"deadbeefcafe1234567890",
		"alice@acme-secret.example",
		"internal/billing/secret_ledger.go",
		"spindle/secret-branch-name",
		"diff --git a/secret.go",
	}

	records := []Record{
		{
			Schema:          SchemaVersion,
			TaskID:          "private-task-98765",
			Attempt:         1,
			RecordedAt:      base,
			Profile:         "corp-custom-profile",
			Harness:         "claude-code",
			Vendor:          "anthropic",
			WorkClass:       "feature",
			DiffAdded:       20,
			DiffDeleted:     10, // 30 -> xs
			WallSeconds:     120,
			CompactionCount: &zero,
			ReviewFirstPass: &yes,
			Outcome:         OutcomeDone,
		},
		{
			Schema:          SchemaVersion,
			TaskID:          "confidential-task-43210",
			Attempt:         1,
			RecordedAt:      base.Add(time.Hour),
			Profile:         "secret-acme-repo",
			Harness:         "claude-code",
			Vendor:          "anthropic",
			WorkClass:       "feature",
			DiffAdded:       15,
			DiffDeleted:     15, // 30 -> xs
			WallSeconds:     90,
			CompactionCount: &two,
			ReviewFirstPass: &no,
			Outcome:         OutcomeBlocked,
		},
		{
			Schema:      SchemaVersion,
			TaskID:      "spindle/secret-branch-name",
			Attempt:     1,
			RecordedAt:  base.Add(2 * time.Hour),
			Profile:     "alice@acme-secret.example",
			Harness:     "codex",
			Vendor:      "openai",
			WorkClass:   "internal/billing/secret_ledger.go", // path-like -> scrubbed to "other"
			DiffAdded:   500,
			DiffDeleted: 600, // 1100 -> xl
			WallSeconds: 300,
			Outcome:     OutcomeDone,
		},
		{
			// Valid-looking kebab-case identifying slugs placed directly in
			// Harness, Vendor, and WorkClass must all be scrubbed to "other".
			Schema:      SchemaVersion,
			TaskID:      "secret-acme-repo",
			Attempt:     1,
			RecordedAt:  base.Add(2*time.Hour + 30*time.Minute),
			Profile:     "secret-acme-repo",
			Harness:     "acme-private-harness",
			Vendor:      "acme-private-vendor",
			WorkClass:   "acme-secret-workclass",
			DiffAdded:   10,
			DiffDeleted: 5, // 15 -> xs
			WallSeconds: 45,
			Outcome:     OutcomeDone,
		},
		{
			// Repository slug directly in Harness/Vendor/WorkClass.
			Schema:      SchemaVersion,
			TaskID:      "secret-acme-repo",
			Attempt:     2,
			RecordedAt:  base.Add(2*time.Hour + 45*time.Minute),
			Profile:     "secret-acme-repo",
			Harness:     "secret-acme-repo",
			Vendor:      "secret-acme-repo",
			WorkClass:   "secret-acme-repo",
			DiffAdded:   12,
			DiffDeleted: 8, // 20 -> xs
			WallSeconds: 50,
			Outcome:     OutcomeDone,
		},
	}

	escapes := []EscapeFollowUp{
		{
			Schema:         SchemaVersion,
			TaskID:         "private-task-98765",
			RecordedAt:     base.Add(3 * time.Hour),
			FollowUpCommit: "deadbeefcafe1234567890",
			Kind:           EscapeFix,
			Reason:         "alice@acme-secret.example fixed internal/billing/secret_ledger.go: diff --git a/secret.go",
		},
	}

	now := base.Add(4 * time.Hour)
	payload := BuildSharePayload(records, escapes, Options{}, now)

	if payload.Schema != ShareSchemaVersion {
		t.Fatalf("Schema = %d, want %d", payload.Schema, ShareSchemaVersion)
	}
	if len(payload.Buckets) != 3 {
		t.Fatalf("len(Buckets) = %d, want 3: %+v", len(payload.Buckets), payload.Buckets)
	}

	// Bucket 0: claude-code / anthropic / feature / xs
	b0 := payload.Buckets[0]
	if b0.Harness != "claude-code" || b0.Vendor != "anthropic" || b0.WorkClass != "feature" || b0.DiffBucket != "xs" {
		t.Fatalf("unexpected bucket 0 identity: %+v", b0)
	}
	if b0.Samples != 2 || b0.DoneCount != 1 || b0.BlockedCount != 1 {
		t.Fatalf("unexpected bucket 0 counts: %+v", b0)
	}
	if b0.R1PassRate == nil || *b0.R1PassRate <= 0 || *b0.R1PassRate >= 1 {
		t.Fatalf("expected R1PassRate in (0,1), got %v", b0.R1PassRate)
	}
	if b0.EscapeRate == nil || math.Abs(*b0.EscapeRate-1.0) > 1e-9 {
		t.Fatalf("expected EscapeRate = 1.0, got %v", b0.EscapeRate)
	}
	if b0.CompactionRate == nil || *b0.CompactionRate <= 0 || *b0.CompactionRate >= 1 {
		t.Fatalf("expected CompactionRate in (0,1), got %v", b0.CompactionRate)
	}

	// Bucket 1: codex / openai / other (scrubbed path) / xl
	b1 := payload.Buckets[1]
	if b1.Harness != "codex" || b1.Vendor != "openai" || b1.WorkClass != "other" || b1.DiffBucket != "xl" {
		t.Fatalf("unexpected bucket 1 identity: %+v", b1)
	}
	if b1.Samples != 1 || b1.DoneCount != 1 || b1.BlockedCount != 0 {
		t.Fatalf("unexpected bucket 1 counts: %+v", b1)
	}
	if b1.R1PassRate != nil || b1.CompactionRate != nil {
		t.Fatalf("expected nil R1PassRate and CompactionRate when unreported, got r1=%v comp=%v", b1.R1PassRate, b1.CompactionRate)
	}
	if b1.EscapeRate == nil || *b1.EscapeRate != 0 {
		t.Fatalf("expected EscapeRate = 0 for non-escaped landed task, got %v", b1.EscapeRate)
	}

	// Bucket 2: other / other / other / xs (unrecognized identifying slugs collapsed)
	b2 := payload.Buckets[2]
	if b2.Harness != "other" || b2.Vendor != "other" || b2.WorkClass != "other" || b2.DiffBucket != "xs" {
		t.Fatalf("unexpected bucket 2 identity: %+v", b2)
	}
	if b2.Samples != 2 || b2.DoneCount != 2 || b2.BlockedCount != 0 {
		t.Fatalf("unexpected bucket 2 counts: %+v", b2)
	}

	// Verify marshaled JSON contains ONLY allowed keys and ZERO sentinel strings.
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	jsonText := string(raw)
	for _, sentinel := range sentinels {
		if strings.Contains(jsonText, sentinel) {
			t.Errorf("exported JSON leaked sentinel %q:\n%s", sentinel, jsonText)
		}
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	allowedTop := map[string]bool{"schema": true, "generated_at": true, "buckets": true}
	for k := range decoded {
		if !allowedTop[k] {
			t.Errorf("unexpected top-level key %q in exported payload", k)
		}
	}
	allowedBucket := map[string]bool{
		"harness": true, "vendor": true, "work_class": true, "diff_bucket": true,
		"samples": true, "done_count": true, "blocked_count": true,
		"r1_pass_rate": true, "escape_rate": true, "compaction_rate": true,
	}
	rawBuckets, ok := decoded["buckets"].([]any)
	if !ok || len(rawBuckets) != 3 {
		t.Fatalf("unexpected decoded buckets: %#v", decoded["buckets"])
	}
	for i, rb := range rawBuckets {
		m, ok := rb.(map[string]any)
		if !ok {
			t.Fatalf("bucket %d is not a JSON object", i)
		}
		for k := range m {
			if !allowedBucket[k] {
				t.Errorf("bucket %d has unexpected key %q", i, k)
			}
		}
		if len(m) != len(allowedBucket) {
			t.Errorf("bucket %d has %d keys, want %d: %v", i, len(m), len(allowedBucket), m)
		}
	}
}

func TestExportStoreReadsTelemetryJSONL(t *testing.T) {
	storeDir := t.TempDir()
	st := Open(storeDir)
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	if err := st.AppendRecord(Record{
		Schema:      SchemaVersion,
		TaskID:      "secret-repo-task-1",
		Attempt:     1,
		RecordedAt:  now.Add(-time.Hour),
		Profile:     "private-profile",
		Harness:     "agy",
		Vendor:      "google",
		WorkClass:   "refactor",
		DiffAdded:   100,
		DiffDeleted: 20, // 120 -> s
		WallSeconds: 60,
		Outcome:     OutcomeDone,
	}); err != nil {
		t.Fatal(err)
	}

	payload, err := ExportStore(st, Options{}, now)
	if err != nil {
		t.Fatalf("ExportStore: %v", err)
	}
	if len(payload.Buckets) != 1 {
		t.Fatalf("len(Buckets) = %d, want 1", len(payload.Buckets))
	}
	b := payload.Buckets[0]
	if b.Harness != "agy" || b.Vendor != "google" || b.WorkClass != "refactor" || b.DiffBucket != "s" || b.Samples != 1 || b.DoneCount != 1 {
		t.Fatalf("unexpected bucket: %+v", b)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret-repo-task-1") || strings.Contains(string(raw), "private-profile") {
		t.Fatalf("ExportStore leaked identifying metadata: %s", raw)
	}
}
