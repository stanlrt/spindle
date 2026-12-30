package nudge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/flock"
)

const (
	nudgeSubdir = "nudge"
	lockFile    = "nudge.lock"
	eventsFile  = "events.jsonl"
	stateExt    = ".json"
	stateSchema = 1
)

// ErrEmptySessionID is returned when an empty session ID is passed to the
// store or tracker.
var ErrEmptySessionID = errors.New("nudge: empty session id")

// SessionHash returns the lowercase hex SHA-256 digest of sessionID.
// Session state files are named by this hash so untrusted session IDs can
// never traverse outside the store directory.
func SessionHash(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return hex.EncodeToString(sum[:])
}

// SessionState holds the persisted per-user-message nudge state of one session.
type SessionState struct {
	Schema              int       `json:"schema"`
	SessionHash         string    `json:"session_hash"`
	MessageIndex        int       `json:"message_index"`
	TokensRead          int       `json:"tokens_read"`
	ReadNudged          bool      `json:"read_nudged"`
	EditReminded        bool      `json:"edit_reminded"`
	DelegatedAfterNudge bool      `json:"delegated_after_nudge"`
	UpdatedAt           time.Time `json:"updated_at"`
}

func newSessionState(hash string) SessionState {
	return SessionState{
		Schema:      stateSchema,
		SessionHash: hash,
	}
}

// EventKind identifies an entry in the append-only nudge telemetry log.
type EventKind string

const (
	EventReadNudge           EventKind = "read_nudge"
	EventEditReminder        EventKind = "edit_reminder"
	EventDelegatedAfterNudge EventKind = "delegated_after_nudge"
	EventNudgeOutcome        EventKind = "nudge_outcome"
)

// Valid reports whether k is a known EventKind.
func (k EventKind) Valid() bool {
	switch k {
	case EventReadNudge, EventEditReminder, EventDelegatedAfterNudge, EventNudgeOutcome:
		return true
	}
	return false
}

// Event is one JSONL line in <storeDir>/nudge/events.jsonl.
type Event struct {
	At           time.Time `json:"at"`
	Kind         EventKind `json:"kind"`
	SessionHash  string    `json:"session_hash"`
	MessageIndex int       `json:"message_index"`
	TokensRead   int       `json:"tokens_read,omitempty"`
	Threshold    int       `json:"threshold,omitempty"`
	Path         string    `json:"path,omitempty"`
	Delegated    *bool     `json:"delegated,omitempty"`
}

// Metrics summarizes orchestrator nudge and delegation outcomes over a list of
// telemetry events.
type Metrics struct {
	ReadNudges          int     `json:"read_nudges"`
	DelegatedAfterNudge int     `json:"delegated_after_nudge"`
	DelegationRate      float64 `json:"delegation_rate"`
	EditReminders       int     `json:"edit_reminders"`
}

// Summarize aggregates nudge and delegation telemetry events into Metrics.
//
// Events with a non-empty SessionHash are deduplicated by (SessionHash,
// MessageIndex) so crash-retried duplicate appends do not inflate counts and
// orphaned delegation/outcome lines (when a preceding read_nudge line was lost)
// still preserve DelegationRate <= 1.0.
func Summarize(events []Event) Metrics {
	type msgKey struct {
		sessionHash  string
		messageIndex int
	}
	readNudgeKeys := make(map[msgKey]bool)
	editReminderKeys := make(map[msgKey]bool)
	delegatedKeys := make(map[msgKey]bool)
	var m Metrics
	for _, e := range events {
		switch e.Kind {
		case EventReadNudge:
			if e.SessionHash == "" {
				m.ReadNudges++
				continue
			}
			k := msgKey{e.SessionHash, e.MessageIndex}
			if !readNudgeKeys[k] {
				readNudgeKeys[k] = true
				m.ReadNudges++
			}
		case EventEditReminder:
			if e.SessionHash == "" {
				m.EditReminders++
				continue
			}
			k := msgKey{e.SessionHash, e.MessageIndex}
			if !editReminderKeys[k] {
				editReminderKeys[k] = true
				m.EditReminders++
			}
		case EventDelegatedAfterNudge:
			if e.SessionHash == "" {
				m.DelegatedAfterNudge++
				continue
			}
			k := msgKey{e.SessionHash, e.MessageIndex}
			if !readNudgeKeys[k] {
				readNudgeKeys[k] = true
				m.ReadNudges++
			}
			if !delegatedKeys[k] {
				delegatedKeys[k] = true
				m.DelegatedAfterNudge++
			}
		case EventNudgeOutcome:
			if e.SessionHash != "" {
				k := msgKey{e.SessionHash, e.MessageIndex}
				if !readNudgeKeys[k] {
					readNudgeKeys[k] = true
					m.ReadNudges++
				}
				if e.Delegated != nil && *e.Delegated && !delegatedKeys[k] {
					delegatedKeys[k] = true
					m.DelegatedAfterNudge++
				}
				continue
			}
			if e.Delegated != nil && *e.Delegated {
				m.DelegatedAfterNudge++
			}
		}
	}
	if m.ReadNudges > 0 {
		m.DelegationRate = float64(m.DelegatedAfterNudge) / float64(m.ReadNudges)
		if m.DelegationRate > 1.0 {
			m.DelegationRate = 1.0
		}
	}
	return m
}

// Store persists per-session nudge state and append-only telemetry events
// under <storeDir>/nudge/.
type Store struct {
	dir      string
	lockWait time.Duration
	write    func(dir, name string, data []byte, perm os.FileMode) error
}

// OpenStore returns a Store rooted at <storeDir>/nudge/. Directories are
// created lazily on the first write.
func OpenStore(storeDir string, lockWait time.Duration) *Store {
	if lockWait <= 0 {
		lockWait = defaultLockWait
	}
	return &Store{
		dir:      filepath.Join(storeDir, nudgeSubdir),
		lockWait: lockWait,
		write:    atomicfile.Write,
	}
}

// Dir returns the path of the nudge storage directory (<storeDir>/nudge).
func (s *Store) Dir() string { return s.dir }

// StatePath returns the atomic state file path for sessionID.
func (s *Store) StatePath(sessionID string) (string, error) {
	if sessionID == "" {
		return "", ErrEmptySessionID
	}
	return filepath.Join(s.dir, SessionHash(sessionID)+stateExt), nil
}

// EventsPath returns the path of the append-only JSONL metrics log.
func (s *Store) EventsPath() string {
	return filepath.Join(s.dir, eventsFile)
}

// LoadState reads the persisted state for sessionID. If no state file exists
// yet, a fresh zero SessionState for that session is returned.
func (s *Store) LoadState(sessionID string) (SessionState, error) {
	if sessionID == "" {
		return SessionState{}, ErrEmptySessionID
	}
	return s.readStateByHash(SessionHash(sessionID))
}

func (s *Store) readStateByHash(hash string) (SessionState, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, hash+stateExt))
	if errors.Is(err, fs.ErrNotExist) {
		return newSessionState(hash), nil
	}
	if err != nil {
		return SessionState{}, fmt.Errorf("nudge: read state: %w", err)
	}
	var st SessionState
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return SessionState{}, fmt.Errorf("nudge: decode state: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return SessionState{}, fmt.Errorf("nudge: decode state: trailing data")
	}
	if st.Schema != stateSchema {
		return SessionState{}, fmt.Errorf("nudge: unsupported state schema %d (want %d)", st.Schema, stateSchema)
	}
	if st.SessionHash != hash {
		return SessionState{}, fmt.Errorf("nudge: state hash mismatch (%q != %q)", st.SessionHash, hash)
	}
	return st, nil
}

func (s *Store) writeStateLocked(st SessionState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("nudge: encode state: %w", err)
	}
	return s.write(s.dir, st.SessionHash+stateExt, append(data, '\n'), 0o644)
}

func (s *Store) appendEventsLocked(events []Event) error {
	if len(events) == 0 {
		return nil
	}
	f, err := os.OpenFile(s.EventsPath(), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("nudge: open events log: %w", err)
	}
	for _, ev := range events {
		line, err := json.Marshal(ev)
		if err != nil {
			_ = f.Close()
			return fmt.Errorf("nudge: encode event: %w", err)
		}
		if err := appendLine(f, append(line, '\n')); err != nil {
			_ = f.Close()
			return fmt.Errorf("nudge: append event: %w", err)
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("nudge: sync events log: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("nudge: close events log: %w", err)
	}
	return nil
}

// withLock acquires the exclusive store lock around fn after ensuring s.dir
// exists.
func (s *Store) withLock(fn func() error) error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("nudge: create store dir: %w", err)
	}
	unlock, err := flock.Lock(filepath.Join(s.dir, lockFile), s.lockWait)
	if err != nil {
		return fmt.Errorf("nudge: lock store: %w", err)
	}
	defer unlock()
	return fn()
}

// Events reads all complete JSONL events from <storeDir>/nudge/events.jsonl.
// Missing log files return nil, nil. Lines cut off by a crash without a
// trailing newline or malformed JSON lines are skipped safely.
func (s *Store) Events() ([]Event, error) {
	data, err := os.ReadFile(s.EventsPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("nudge: read events log: %w", err)
	}
	lastNL := bytes.LastIndexByte(data, '\n')
	if lastNL < 0 {
		return nil, nil
	}
	data = data[:lastNL+1]
	var out []Event
	for line := range bytes.Lines(data) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var ev Event
		if err := json.Unmarshal(trimmed, &ev); err != nil {
			continue // skip line corrupted or cut off by a crash
		}
		if !ev.Kind.Valid() {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

// appendLine writes a line to the end of f. If an earlier crash left a partial
// line without a trailing newline, a newline is prepended first so the new
// record starts cleanly on its own line.
func appendLine(f *os.File, line []byte) error {
	if end, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	} else if end > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, end-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err := f.Write(line)
	return err
}
