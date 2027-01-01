// Package telemetry implements the model-agnostic rolling behavioral telemetry
// log, aggregation engine, advisory signals, and raw-record retention pruning.
package telemetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode"
)

// SchemaVersion is the current schema version for telemetry records and
// escape follow-up events.
const SchemaVersion = 1

// timingTolerance allows small floating-point rounding drift when checking
// ToolSeconds + WaitSeconds <= WallSeconds.
const timingTolerance = 1e-3

// EventKind identifies the payload carried by a JSONL Event line.
type EventKind string

const (
	KindRecord EventKind = "record"
	KindEscape EventKind = "escape"
)

// Outcome is the terminal result of a task or attempt slice.
type Outcome string

const (
	OutcomeDone      Outcome = "done"
	OutcomeBlocked   Outcome = "blocked"
	OutcomeCancelled Outcome = "cancelled"
	OutcomeReverted  Outcome = "reverted"
)

// EscapeKind classifies a post-land follow-up that remediates a landed task.
type EscapeKind string

const (
	EscapeRevert EscapeKind = "revert"
	EscapeFix    EscapeKind = "fix"
)

// Event is one append-only line in telemetry.jsonl.
type Event struct {
	Kind   EventKind       `json:"kind"`
	Record *Record         `json:"record,omitempty"`
	Escape *EscapeFollowUp `json:"escape,omitempty"`
}

// Record captures lightweight per-task/per-attempt behavioral signals.
// Pointer fields distinguish unknown/unreported measurements (nil) from zero.
type Record struct {
	Schema     int       `json:"schema"`
	TaskID     string    `json:"task_id"`
	Attempt    int       `json:"attempt"`
	RecordedAt time.Time `json:"recorded_at"`
	Profile    string    `json:"profile"`
	Harness    string    `json:"harness"`
	Vendor     string    `json:"vendor"`
	WorkClass  string    `json:"work_class,omitempty"`

	DiffAdded   int     `json:"diff_added"`
	DiffDeleted int     `json:"diff_deleted"`
	WallSeconds float64 `json:"wall_seconds"`
	ToolSeconds float64 `json:"tool_seconds"`
	WaitSeconds float64 `json:"wait_seconds"`

	// CompactionCount is nil when the harness does not expose compaction
	// counts. Never confuse unknown (nil) with zero.
	CompactionCount *int `json:"compaction_count"`

	// ReviewFirstPass is nil when no end review ran for this slice.
	ReviewFirstPass   *bool    `json:"review_first_pass"`
	ReviewCrossVendor bool     `json:"review_cross_vendor"`
	ReviewCoverage    *float64 `json:"review_coverage"`
	ReviewShards      int      `json:"review_shards"`
	ReviewRounds      int      `json:"review_rounds"`

	GateRuns       int     `json:"gate_runs"`
	GateFlakes     int     `json:"gate_flakes,omitempty"`
	LocalMisses    int     `json:"local_misses"`
	BlockingChecks int     `json:"blocking_checks"`
	Swings         int     `json:"swings"`
	Outcome        Outcome `json:"outcome"`
}

// EscapeFollowUp links a post-land revert or fix commit to an earlier landed
// TaskID without mutating historical append-only lines.
type EscapeFollowUp struct {
	Schema         int        `json:"schema"`
	TaskID         string     `json:"task_id"`
	RecordedAt     time.Time  `json:"recorded_at"`
	FollowUpCommit string     `json:"follow_up_commit"`
	Kind           EscapeKind `json:"kind"`
	Reason         string     `json:"reason,omitempty"`
}

// DiffLines returns the total added and deleted lines for r.
func (r Record) DiffLines() int {
	return r.DiffAdded + r.DiffDeleted
}

// Normalize returns a copy of r with RecordedAt converted to UTC.
func (r Record) Normalize() Record {
	r.RecordedAt = r.RecordedAt.UTC()
	return r
}

// Normalize returns a copy of f with RecordedAt converted to UTC.
func (f EscapeFollowUp) Normalize() EscapeFollowUp {
	f.RecordedAt = f.RecordedAt.UTC()
	return f
}

// Normalize returns a copy of e with timestamps converted to UTC.
func (e Event) Normalize() Event {
	out := e
	if e.Record != nil {
		rec := e.Record.Normalize()
		out.Record = &rec
	}
	if e.Escape != nil {
		esc := e.Escape.Normalize()
		out.Escape = &esc
	}
	return out
}

// Validate checks e and its active payload against all schema and domain rules.
func (e Event) Validate() error {
	switch e.Kind {
	case KindRecord:
		if e.Record == nil {
			return errors.New("telemetry: record event missing record payload")
		}
		if e.Escape != nil {
			return errors.New("telemetry: record event must not carry escape payload")
		}
		return e.Record.Validate()
	case KindEscape:
		if e.Escape == nil {
			return errors.New("telemetry: escape event missing escape payload")
		}
		if e.Record != nil {
			return errors.New("telemetry: escape event must not carry record payload")
		}
		return e.Escape.Validate()
	default:
		return fmt.Errorf("telemetry: unknown event kind %q", e.Kind)
	}
}

// Validate rejects malformed schema versions, missing or invalid identifiers,
// control characters, negative counts, inconsistent timing breakdowns,
// out-of-range coverage values, and unknown outcomes.
func (r Record) Validate() error {
	if r.Schema != SchemaVersion {
		return fmt.Errorf("telemetry: unsupported schema %d (want %d)", r.Schema, SchemaVersion)
	}
	if err := validateID("task_id", r.TaskID); err != nil {
		return err
	}
	if r.Attempt < 1 {
		return fmt.Errorf("telemetry: attempt must be >= 1, got %d", r.Attempt)
	}
	if r.RecordedAt.IsZero() {
		return errors.New("telemetry: recorded_at is required")
	}
	if err := validateTag("profile", r.Profile, true); err != nil {
		return err
	}
	if err := validateTag("harness", r.Harness, true); err != nil {
		return err
	}
	if err := validateTag("vendor", r.Vendor, true); err != nil {
		return err
	}
	if err := validateTag("work_class", r.WorkClass, false); err != nil {
		return err
	}

	if r.DiffAdded < 0 {
		return fmt.Errorf("telemetry: diff_added must be >= 0, got %d", r.DiffAdded)
	}
	if r.DiffDeleted < 0 {
		return fmt.Errorf("telemetry: diff_deleted must be >= 0, got %d", r.DiffDeleted)
	}
	if err := validateNonNegFloat("wall_seconds", r.WallSeconds); err != nil {
		return err
	}
	if err := validateNonNegFloat("tool_seconds", r.ToolSeconds); err != nil {
		return err
	}
	if err := validateNonNegFloat("wait_seconds", r.WaitSeconds); err != nil {
		return err
	}
	tol := min(timingTolerance, r.WallSeconds*1e-3)
	if r.ToolSeconds+r.WaitSeconds > r.WallSeconds+tol {
		return fmt.Errorf("telemetry: tool_seconds (%.3f) + wait_seconds (%.3f) exceeds wall_seconds (%.3f)",
			r.ToolSeconds, r.WaitSeconds, r.WallSeconds)
	}

	if r.CompactionCount != nil && *r.CompactionCount < 0 {
		return fmt.Errorf("telemetry: compaction_count must be >= 0, got %d", *r.CompactionCount)
	}

	if r.ReviewCoverage != nil {
		cov := *r.ReviewCoverage
		if math.IsNaN(cov) || math.IsInf(cov, 0) || cov < 0 || cov > 1 {
			return fmt.Errorf("telemetry: review_coverage must be in [0, 1], got %v", cov)
		}
	}
	if r.ReviewShards < 0 {
		return fmt.Errorf("telemetry: review_shards must be >= 0, got %d", r.ReviewShards)
	}
	if r.ReviewRounds < 0 {
		return fmt.Errorf("telemetry: review_rounds must be >= 0, got %d", r.ReviewRounds)
	}

	if r.GateRuns < 0 {
		return fmt.Errorf("telemetry: gate_runs must be >= 0, got %d", r.GateRuns)
	}
	if r.GateFlakes < 0 {
		return fmt.Errorf("telemetry: gate_flakes must be >= 0, got %d", r.GateFlakes)
	}
	if r.LocalMisses < 0 {
		return fmt.Errorf("telemetry: local_misses must be >= 0, got %d", r.LocalMisses)
	}
	if r.BlockingChecks < 0 {
		return fmt.Errorf("telemetry: blocking_checks must be >= 0, got %d", r.BlockingChecks)
	}
	if r.Swings < 0 {
		return fmt.Errorf("telemetry: swings must be >= 0, got %d", r.Swings)
	}

	if !validOutcome(r.Outcome) {
		return fmt.Errorf("telemetry: unknown outcome %q", r.Outcome)
	}
	return nil
}

// Validate checks f against schema, identifier, timestamp, and kind rules.
func (f EscapeFollowUp) Validate() error {
	if f.Schema != SchemaVersion {
		return fmt.Errorf("telemetry: unsupported escape schema %d (want %d)", f.Schema, SchemaVersion)
	}
	if err := validateID("task_id", f.TaskID); err != nil {
		return err
	}
	if f.RecordedAt.IsZero() {
		return errors.New("telemetry: escape recorded_at is required")
	}
	if err := validateID("follow_up_commit", f.FollowUpCommit); err != nil {
		return err
	}
	if !validEscapeKind(f.Kind) {
		return fmt.Errorf("telemetry: unknown escape kind %q", f.Kind)
	}
	if hasControlChar(f.Reason) {
		return errors.New("telemetry: reason contains control character")
	}
	return nil
}

func validOutcome(o Outcome) bool {
	switch o {
	case OutcomeDone, OutcomeBlocked, OutcomeCancelled, OutcomeReverted:
		return true
	default:
		return false
	}
}

func validEscapeKind(k EscapeKind) bool {
	switch k {
	case EscapeRevert, EscapeFix:
		return true
	default:
		return false
	}
}

func validateID(field, value string) error {
	if value == "" {
		return fmt.Errorf("telemetry: %s is required", field)
	}
	if hasControlChar(value) {
		return fmt.Errorf("telemetry: %s contains control character", field)
	}
	if strings.ContainsFunc(value, unicode.IsSpace) {
		return fmt.Errorf("telemetry: %s must not contain whitespace", field)
	}
	return nil
}

func validateTag(field, value string, required bool) error {
	if value == "" {
		if required {
			return fmt.Errorf("telemetry: %s is required", field)
		}
		return nil
	}
	if hasControlChar(value) {
		return fmt.Errorf("telemetry: %s contains control character", field)
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("telemetry: %s must not have leading or trailing whitespace", field)
	}
	return nil
}

func validateNonNegFloat(field string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("telemetry: %s must be finite, got %v", field, v)
	}
	if v < 0 {
		return fmt.Errorf("telemetry: %s must be >= 0, got %v", field, v)
	}
	return nil
}

func hasControlChar(s string) bool {
	return strings.ContainsFunc(s, unicode.IsControl)
}

func marshalEventLine(e Event) ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	norm := e.Normalize()
	raw, err := json.Marshal(norm)
	if err != nil {
		return nil, fmt.Errorf("telemetry: encode event: %w", err)
	}
	return append(raw, '\n'), nil
}

func unmarshalEventLine(line []byte) (Event, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var e Event
	if err := dec.Decode(&e); err != nil {
		return Event{}, err
	}
	// Reject trailing tokens on the same JSONL line.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Event{}, errors.New("telemetry: trailing data on event line")
	}
	if err := e.Validate(); err != nil {
		return Event{}, err
	}
	return e.Normalize(), nil
}
