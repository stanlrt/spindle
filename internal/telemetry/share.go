package telemetry

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// ShareSchemaVersion is the schema version for privacy-strict anonymized
// telemetry export payloads.
const ShareSchemaVersion = 1

// Closed allowlists of generic, non-identifying tag values permitted in
// exported payloads. Any unrecognized harness, vendor, or repo-specific
// work_class (including valid-looking slugs such as a repository name) is
// scrubbed to "other" so identifying repository strings can never leak.
var (
	allowedShareHarnesses = map[string]bool{
		"claude-code": true,
		"codex":       true,
		"agy":         true,
		"copilot":     true,
		"fake":        true,
	}
	allowedShareVendors = map[string]bool{
		"anthropic": true,
		"openai":    true,
		"google":    true,
		"github":    true,
		"fake":      true,
	}
	allowedShareWorkClasses = map[string]bool{
		"feature":      true,
		"bugfix":       true,
		"fix":          true,
		"refactor":     true,
		"docs":         true,
		"test":         true,
		"tests":        true,
		"chore":        true,
		"perf":         true,
		"security":     true,
		"schema":       true,
		"migration":    true,
		"migrations":   true,
		"infra":        true,
		"ci":           true,
		"ui":           true,
		"api":          true,
		"build":        true,
		"deps":         true,
		"config":       true,
		"unclassified": true,
	}
)

// SharePayload is a strictly anonymized aggregate telemetry payload suitable
// for opt-in sharing or CI/collector ingestion. It intentionally excludes
// repository names, task IDs, profile names, file paths, branch names, commit
// SHAs, author identifiers, and diffs.
type SharePayload struct {
	Schema      int           `json:"schema"`
	GeneratedAt time.Time     `json:"generated_at"`
	Buckets     []ShareBucket `json:"buckets"`
}

// ShareBucket holds non-identifying aggregate metrics for a single
// (harness, vendor, work_class, diff_bucket) cohort.
type ShareBucket struct {
	Harness        string   `json:"harness"`
	Vendor         string   `json:"vendor"`
	WorkClass      string   `json:"work_class"`
	DiffBucket     string   `json:"diff_bucket"`
	Samples        int      `json:"samples"`
	DoneCount      int      `json:"done_count"`
	BlockedCount   int      `json:"blocked_count"`
	R1PassRate     *float64 `json:"r1_pass_rate"`
	EscapeRate     *float64 `json:"escape_rate"`
	CompactionRate *float64 `json:"compaction_rate"`
}

type shareBucketKey struct {
	harness    string
	vendor     string
	workClass  string
	diffBucket string
}

// ClassifyDiffBucket maps a total diff line count (added + deleted) into a
// coarse non-identifying size bucket: "xs", "s", "m", "l", or "xl".
func ClassifyDiffBucket(diffLines int) string {
	switch {
	case diffLines <= 35:
		return "xs"
	case diffLines <= 150:
		return "s"
	case diffLines <= 400:
		return "m"
	case diffLines <= 1000:
		return "l"
	default:
		return "xl"
	}
}

func diffBucketRank(bucket string) int {
	switch bucket {
	case "xs":
		return 0
	case "s":
		return 1
	case "m":
		return 2
	case "l":
		return 3
	case "xl":
		return 4
	default:
		return 5
	}
}

// sanitizeShareTag restricts exported bucket dimensions to a closed allowlist
// of generic, non-identifying values. Empty values map to emptyFallback; any
// unrecognized value (including valid-looking slugs such as a repository name,
// custom vendor/harness name, or repo-specific work class) maps to "other".
func sanitizeShareTag(raw string, allowed map[string]bool, emptyFallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return emptyFallback
	}
	if allowed[s] {
		return s
	}
	return "other"
}

// BuildSharePayload aggregates records and escapes into a strictly anonymized
// SharePayload. When now is zero, time.Now().UTC() is used for GeneratedAt.
func BuildSharePayload(records []Record, escapes []EscapeFollowUp, opts Options, now time.Time) SharePayload {
	if now.IsZero() {
		now = time.Now()
	}
	payload := SharePayload{
		Schema:      ShareSchemaVersion,
		GeneratedAt: now.UTC(),
		Buckets:     []ShareBucket{},
	}
	if len(records) == 0 {
		return payload
	}

	cfg := opts.withDefaults()
	sorted := sortRecords(records)
	escapesByTask := indexEscapes(escapes)

	groups := make(map[shareBucketKey][]Record)
	for _, r := range sorted {
		k := shareBucketKey{
			harness:    sanitizeShareTag(r.Harness, allowedShareHarnesses, "unknown"),
			vendor:     sanitizeShareTag(r.Vendor, allowedShareVendors, "unknown"),
			workClass:  sanitizeShareTag(r.WorkClass, allowedShareWorkClasses, ""),
			diffBucket: ClassifyDiffBucket(r.DiffLines()),
		}
		groups[k] = append(groups[k], r)
	}

	keys := make([]shareBucketKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b shareBucketKey) int {
		if c := cmp.Compare(a.harness, b.harness); c != 0 {
			return c
		}
		if c := cmp.Compare(a.vendor, b.vendor); c != 0 {
			return c
		}
		if c := cmp.Compare(a.workClass, b.workClass); c != 0 {
			return c
		}
		return cmp.Compare(diffBucketRank(a.diffBucket), diffBucketRank(b.diffBucket))
	})

	payload.Buckets = make([]ShareBucket, 0, len(keys))
	for _, k := range keys {
		st := computeStats(groups[k], escapesByTask, cfg)
		payload.Buckets = append(payload.Buckets, ShareBucket{
			Harness:        k.harness,
			Vendor:         k.vendor,
			WorkClass:      k.workClass,
			DiffBucket:     k.diffBucket,
			Samples:        st.Samples,
			DoneCount:      st.DoneCount,
			BlockedCount:   st.BlockedCount,
			R1PassRate:     st.ReviewFirstPassRate,
			EscapeRate:     st.EscapeRate,
			CompactionRate: st.CompactionRate,
		})
	}
	return payload
}

// ExportStore reads telemetry.jsonl from s and builds a strictly anonymized
// SharePayload.
func ExportStore(s *Store, opts Options, now time.Time) (SharePayload, error) {
	res, err := s.ReadAll()
	if err != nil {
		return SharePayload{}, err
	}
	return BuildSharePayload(res.Records, res.Escapes, opts, now), nil
}
