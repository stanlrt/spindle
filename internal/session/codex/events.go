package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	maxDiagnosticLines = 20
	// maxThreadScanLines bounds how many leading lines readThreadIDFromLog
	// inspects when recovering a session id from an unowned job log.
	maxThreadScanLines = 64
)

// streamSummary is the strict parse result of a `codex exec --json` log.
type streamSummary struct {
	threadID         string
	hasThreadStarted bool
	hasTurnStarted   bool
	hasTurnCompleted bool
	hasTurnFailed    bool
	turnFailMsg      string
	topErrorMsg      string
	// corruptLine (1-based) and corruptErr record the first malformed or
	// schema-invalid JSON event line. Never ignored on a clean exit.
	corruptLine int
	corruptErr  error
	// diagnostics holds non-JSON lines (stderr warnings/errors or supervisor
	// notices written to the shared job log).
	diagnostics []string
}

func parseLogFile(path string, complete bool) (streamSummary, error) {
	f, err := os.Open(path)
	if err != nil {
		return streamSummary{}, err
	}
	defer f.Close()
	return parseStream(f, complete)
}

// readThreadIDFromLog reads only the leading lines of path and stops as soon
// as `thread.started` is seen, avoiding full-EOF parsing of large historical
// logs.
func readThreadIDFromLog(path string, complete bool) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	for lineNo := 1; lineNo <= maxThreadScanLines; lineNo++ {
		chunk, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		if len(chunk) == 0 && errors.Is(err, io.EOF) {
			break
		}
		hasNewline := len(chunk) > 0 && chunk[len(chunk)-1] == '\n'
		if !hasNewline && !complete {
			break
		}
		line := strings.TrimSpace(string(bytes.TrimRight(chunk, "\r\n")))
		if line != "" && !strings.HasPrefix(line, "spindle: ") && looksLikeJSON(line) {
			ev, parseErr := parseEventLine(line)
			if parseErr == nil && ev.Type == "thread.started" {
				if validSessionID(ev.ThreadID) {
					return ev.ThreadID, nil
				}
				return "", nil
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return "", nil
}

// parseStream reads JSONL events from r without any line-length cap (unlike
// bufio.Scanner's 64 KiB limit). When complete is false (the job is still
// alive), a trailing fragment without a newline is ignored because codex may
// still be writing it. When complete is true (the job has exited), every
// non-empty line is validated strictly.
func parseStream(r io.Reader, complete bool) (streamSummary, error) {
	var s streamSummary
	br := bufio.NewReader(r)
	lineNo := 0
	for {
		chunk, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return s, err
		}
		if len(chunk) == 0 && errors.Is(err, io.EOF) {
			break
		}
		lineNo++
		hasNewline := len(chunk) > 0 && chunk[len(chunk)-1] == '\n'
		if !hasNewline && !complete {
			// Process is still running and has not flushed the newline yet.
			break
		}
		line := strings.TrimSpace(string(bytes.TrimRight(chunk, "\r\n")))
		if line != "" {
			s.consumeLine(lineNo, line)
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return s, nil
}

func (s *streamSummary) consumeLine(lineNo int, line string) {
	if strings.HasPrefix(line, "spindle: ") {
		s.addDiag(line)
		return
	}
	if !looksLikeJSON(line) {
		s.addDiag(line)
		return
	}
	ev, err := parseEventLine(line)
	if err != nil {
		if s.corruptErr == nil {
			s.corruptLine = lineNo
			s.corruptErr = err
		}
		return
	}
	switch ev.Type {
	case "thread.started":
		if ev.ThreadID == "" {
			if s.corruptErr == nil {
				s.corruptLine = lineNo
				s.corruptErr = errors.New("thread.started event lacks thread_id")
			}
			return
		}
		if !s.hasThreadStarted {
			s.hasThreadStarted = true
			s.threadID = ev.ThreadID
		}
	case "turn.started":
		s.hasTurnStarted = true
	case "turn.completed":
		s.hasTurnCompleted = true
	case "turn.failed":
		s.hasTurnFailed = true
		if msg := decodeErrorMessage(ev.Error); msg != "" {
			s.turnFailMsg = msg
		} else if msg := decodeStringField(ev.Message); msg != "" {
			s.turnFailMsg = msg
		}
	case "error":
		// Top-level error event (distinct from item.completed with item.type=="error",
		// which Codex uses for non-fatal warnings).
		if msg := decodeStringField(ev.Message); msg != "" {
			s.topErrorMsg = msg
		} else if msg := decodeErrorMessage(ev.Error); msg != "" {
			s.topErrorMsg = msg
		}
	}
}

func decodeStringField(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func decodeErrorMessage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Message != "" {
		return obj.Message
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

func (s *streamSummary) addDiag(line string) {
	if len(s.diagnostics) < maxDiagnosticLines {
		s.diagnostics = append(s.diagnostics, line)
	}
}

// looksLikeJSON identifies lines that attempt to be JSON values so malformed
// or schema-invalid JSON lines are caught without misclassifying Rust/tracing
// stderr lines like "[2026-12-30T03:00:00Z WARN codex_core] ...".
func looksLikeJSON(line string) bool {
	if line == "" {
		return false
	}
	if line[0] == '{' {
		return true
	}
	if line[0] == '[' {
		return json.Valid([]byte(line))
	}
	return line == "null" || line == "true" || line == "false"
}

type codexEvent struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Message  json.RawMessage `json:"message"`
	Error    json.RawMessage `json:"error"`
}

// parseEventLine strictly decodes a single JSONL event object. It rejects
// non-objects, trailing tokens, malformed JSON, and missing/non-string "type".
func parseEventLine(line string) (codexEvent, error) {
	dec := json.NewDecoder(strings.NewReader(line))
	tok, err := dec.Token()
	if err != nil {
		return codexEvent{}, fmt.Errorf("invalid JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return codexEvent{}, fmt.Errorf("expected JSON object, got %v", tok)
	}

	// Re-decode the full object and verify no trailing tokens exist.
	dec = json.NewDecoder(strings.NewReader(line))
	var ev codexEvent
	if err := dec.Decode(&ev); err != nil {
		return codexEvent{}, fmt.Errorf("invalid event JSON: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return codexEvent{}, errors.New("unexpected trailing data after JSON object")
	}
	if ev.Type == "" {
		return codexEvent{}, errors.New(`event object lacks string "type" field`)
	}
	return ev, nil
}
