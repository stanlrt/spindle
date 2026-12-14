package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// StepFacts are facts about one finished step that the agent harness knows
// and the report does not.
type StepFacts struct {
	AgentID      string `json:"agent_id,omitempty"`
	InputTokens  *int   `json:"input_tokens,omitempty"`
	OutputTokens *int   `json:"output_tokens,omitempty"`
	Tokens       *int   `json:"tokens,omitempty"`
}

// FactsPath is facts/<FileName(step, 0)>.json. It creates nothing.
func (s *Store) FactsPath(step string) string {
	return filepath.Join(s.Dir, "facts", FileName(step, 0)+".json")
}

// WriteFacts stores f for step atomically, creating the facts directory.
func (s *Store) WriteFacts(step string, f StepFacts) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("state: encode facts: %w", err)
	}
	p := s.FactsPath(step)
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("state: create facts dir: %w", err)
	}
	return WriteFileAtomic(dir, filepath.Base(p), append(b, '\n'))
}

// RemoveFacts deletes the facts of step, so a new attempt starts without the
// previous attempt's facts. A missing file is not an error.
func (s *Store) RemoveFacts(step string) error {
	err := os.Remove(s.FactsPath(step))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("state: remove facts: %w", err)
	}
	return nil
}

// ReadFacts returns the facts of step. A missing file is zero, false, nil.
func (s *Store) ReadFacts(step string) (StepFacts, bool, error) {
	var f StepFacts
	b, err := os.ReadFile(s.FactsPath(step))
	if errors.Is(err, fs.ErrNotExist) {
		return f, false, nil
	}
	if err != nil {
		return f, false, fmt.Errorf("state: read facts: %w", err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return StepFacts{}, false, fmt.Errorf("state: decode facts %s: %w", s.FactsPath(step), err)
	}
	return f, true, nil
}
