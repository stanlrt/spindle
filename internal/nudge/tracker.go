package nudge

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// ErrEmptyStoreDir is returned when NewTracker is called with an empty or
// whitespace-only storeDir.
var ErrEmptyStoreDir = errors.New("nudge: empty store dir")

// Option customizes a Tracker.
type Option func(*Tracker)

// WithClock overrides the clock used for timestamps in state and telemetry.
func WithClock(now func() time.Time) Option {
	return func(t *Tracker) {
		if now != nil {
			t.now = now
		}
	}
}

// Tracker evaluates orchestrator read/edit/delegation observations against
// Config, persists per-session state atomically, and records append-only
// telemetry outcomes.
type Tracker struct {
	cfg   Config
	store *Store
	now   func() time.Time
}

// NewTracker validates storeDir and cfg and constructs a Tracker backed by
// <storeDir>/nudge/.
func NewTracker(storeDir string, cfg Config, opts ...Option) (*Tracker, error) {
	if strings.TrimSpace(storeDir) == "" {
		return nil, ErrEmptyStoreDir
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg.ExcludedGlobs = slices.Clone(cfg.ExcludedGlobs)
	t := &Tracker{
		cfg:   cfg,
		store: OpenStore(storeDir, cfg.lockWait()),
		now:   time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	return t, nil
}

// Store returns the underlying Store.
func (t *Tracker) Store() *Store { return t.store }

// State returns the current persisted state for sessionID.
func (t *Tracker) State(sessionID string) (SessionState, error) {
	return t.store.LoadState(sessionID)
}

// Events returns all recorded nudge telemetry events in the store.
func (t *Tracker) Events() ([]Event, error) {
	return t.store.Events()
}

// Metrics reads the store's telemetry log and returns the summarized Metrics.
func (t *Tracker) Metrics() (Metrics, error) {
	events, err := t.store.Events()
	if err != nil {
		return Metrics{}, err
	}
	return Summarize(events), nil
}

// OnUserMessage marks the start of a new user message for sessionID.
//
// If a read nudge fired during the previous message, it finalizes and logs
// whether the orchestrator delegated after that nudge. It then resets the
// per-message token counter and once-per-message flags.
func (t *Tracker) OnUserMessage(sessionID string) error {
	if sessionID == "" {
		return ErrEmptySessionID
	}
	if !t.cfg.active() {
		return nil
	}
	hash := SessionHash(sessionID)
	now := t.now().UTC()
	return t.store.withLock(func() error {
		st, err := t.store.readStateByHash(hash)
		if err != nil {
			return err
		}
		var events []Event
		if st.ReadNudged {
			delegated := st.DelegatedAfterNudge
			events = append(events, Event{
				At:           now,
				Kind:         EventNudgeOutcome,
				SessionHash:  hash,
				MessageIndex: st.MessageIndex,
				TokensRead:   st.TokensRead,
				Threshold:    t.cfg.NudgeTokens,
				Delegated:    &delegated,
			})
		}
		st.MessageIndex++
		st.TokensRead = 0
		st.ReadNudged = false
		st.EditReminded = false
		st.DelegatedAfterNudge = false
		st.UpdatedAt = now
		if err := t.store.appendEventsLocked(events); err != nil {
			return err
		}
		return t.store.writeStateLocked(st)
	})
}

// OnObservation updates session state for obs and returns an advisory Decision.
//
// Builders, reviewers, and configurations with NudgeTokens <= 0 never trigger
// read nudges or edit reminders. An active orchestrator receives at most one
// KindReadNudge and at most one KindEditReminder per user message.
func (t *Tracker) OnObservation(sessionID string, obs Observation) (Decision, error) {
	if sessionID == "" {
		return Decision{}, ErrEmptySessionID
	}
	if !obs.Kind.Valid() {
		return Decision{}, fmt.Errorf("nudge: unknown observation kind %q", obs.Kind)
	}
	if !t.cfg.active() {
		return Decision{}, nil
	}
	if obs.Kind == ObsUserMessage {
		return Decision{}, t.OnUserMessage(sessionID)
	}

	hash := SessionHash(sessionID)
	now := t.now().UTC()
	var decision Decision
	err := t.store.withLock(func() error {
		st, err := t.store.readStateByHash(hash)
		if err != nil {
			return err
		}
		var events []Event
		dirty := false

		switch obs.Kind {
		case ObsRead, ObsCommand, ObsWeb:
			if shouldCountReadWithRoot(t.cfg.RepoRoot, obs, t.cfg.ExcludedGlobs) {
				tokens := EstimateTokens(obs.Content, obs.Bytes)
				if tokens > 0 {
					if st.TokensRead > math.MaxInt-tokens {
						st.TokensRead = math.MaxInt
					} else {
						st.TokensRead += tokens
					}
					dirty = true
				}
				if !st.ReadNudged && st.TokensRead > t.cfg.NudgeTokens {
					st.ReadNudged = true
					dirty = true
					decision = Decision{
						Steer:      true,
						Kind:       KindReadNudge,
						Message:    readNudgeMessage(st.TokensRead, t.cfg.NudgeTokens),
						TokensRead: st.TokensRead,
						Threshold:  t.cfg.NudgeTokens,
					}
					events = append(events, Event{
						At:           now,
						Kind:         EventReadNudge,
						SessionHash:  hash,
						MessageIndex: st.MessageIndex,
						TokensRead:   st.TokensRead,
						Threshold:    t.cfg.NudgeTokens,
					})
				}
			}

		case ObsEdit:
			if !obs.IsSubagentResult && t.cfg.WarnProductEdit && !st.EditReminded && isProductEditWithRoot(t.cfg.RepoRoot, obs.Path) {
				st.EditReminded = true
				dirty = true
				cleanPath := NormalizePath(t.cfg.RepoRoot, obs.Path)
				decision = Decision{
					Steer:      true,
					Kind:       KindEditReminder,
					Message:    editReminderMessage(cleanPath),
					TokensRead: st.TokensRead,
					Threshold:  t.cfg.NudgeTokens,
				}
				events = append(events, Event{
					At:           now,
					Kind:         EventEditReminder,
					SessionHash:  hash,
					MessageIndex: st.MessageIndex,
					TokensRead:   st.TokensRead,
					Threshold:    t.cfg.NudgeTokens,
					Path:         cleanPath,
				})
			}

		case ObsDelegate:
			if st.ReadNudged && !st.DelegatedAfterNudge {
				st.DelegatedAfterNudge = true
				dirty = true
				events = append(events, Event{
					At:           now,
					Kind:         EventDelegatedAfterNudge,
					SessionHash:  hash,
					MessageIndex: st.MessageIndex,
					TokensRead:   st.TokensRead,
					Threshold:    t.cfg.NudgeTokens,
				})
			}

		case ObsUserMessage:
			// Handled before acquiring the lock.
		}

		if !dirty && len(events) == 0 {
			return nil
		}
		st.UpdatedAt = now
		if err := t.store.appendEventsLocked(events); err != nil {
			return err
		}
		return t.store.writeStateLocked(st)
	})
	if err != nil {
		return Decision{}, err
	}
	return decision, nil
}

func readNudgeMessage(tokensRead, threshold int) string {
	return fmt.Sprintf(
		"Orchestrator advisory: you have read approximately %d tokens in this user message (threshold: %d). Consider delegating further exploration to a subagent with a narrow question instead of reading more product files directly.",
		tokensRead, threshold,
	)
}

func editReminderMessage(cleanPath string) string {
	return fmt.Sprintf(
		"Orchestrator advisory: %s is product code rather than a spindle planning/control file. Prefer delegating product-code edits to a builder task or subagent instead of editing product code directly.",
		cleanPath,
	)
}
