package agy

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
	// maxInitScanLines bounds how many leading lines readConversationIDFromLog
	// inspects when recovering a session id from an unowned job log.
	maxInitScanLines = 64
)

// streamSummary is the strict parse result of an `agy --output-format stream-json` log.
type streamSummary struct {
	conversationID string
	hasInit        bool
	hasResult      bool
	resultStatus   string
	resultError    string
	topErrorMsg    string
	deniedActions  []string
	// corruptLine (1-based) and corruptErr record the first malformed or
	// schema-invalid JSON event line. Never ignored on a clean exit.
	corruptLine int
	corruptErr  error
	// diagnostics holds non-JSON lines (stderr warnings/errors or supervisor
	// notices written to the shared job log).
	diagnostics []string
}

func (s streamSummary) resultFailed() bool {
	if s.resultError != "" {
		return true
	}
	if s.hasResult && s.resultStatus != "" && !strings.EqualFold(s.resultStatus, "SUCCESS") {
		return true
	}
	return false
}

func parseLogFile(path string, complete bool) (streamSummary, error) {
	f, err := os.Open(path)
	if err != nil {
		return streamSummary{}, err
	}
	defer f.Close()
	return parseStream(f, complete)
}

// readConversationIDFromLog reads only the leading lines of path and stops as
// soon as the `init` event is seen, avoiding full-EOF parsing of large
// historical logs.
func readConversationIDFromLog(path string, complete bool) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	for lineNo := 1; lineNo <= maxInitScanLines; lineNo++ {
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
			if parseErr == nil && ev.Event == "init" {
				cid := ev.initConversationID()
				if validSessionID(cid) {
					return cid, nil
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

// parseStream reads NDJSON events from r without any line-length cap (unlike
// bufio.Scanner's 64 KiB limit). When complete is false (the job is still
// alive), a trailing fragment without a newline is ignored because agy may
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
	switch ev.Event {
	case "init":
		cid := ev.initConversationID()
		if cid == "" {
			if s.corruptErr == nil {
				s.corruptLine = lineNo
				s.corruptErr = errors.New("init event lacks conversation_id")
			}
			return
		}
		if !s.hasInit {
			s.hasInit = true
			s.conversationID = cid
		}
	case "result":
		trimmed := bytes.TrimSpace(ev.Result)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			if s.corruptErr == nil {
				s.corruptLine = lineNo
				s.corruptErr = errors.New("result event lacks JSON object result payload")
			}
			return
		}
		var res agyResult
		if err := json.Unmarshal(trimmed, &res); err != nil {
			if s.corruptErr == nil {
				s.corruptLine = lineNo
				s.corruptErr = fmt.Errorf("invalid result payload: %w", err)
			}
			return
		}
		s.hasResult = true
		if res.Status != "" {
			s.resultStatus = res.Status
		}
		if msg := decodeErrorMessage(res.Error); msg != "" {
			s.resultError = msg
		} else if msg := decodeErrorMessage(ev.Error); msg != "" {
			s.resultError = msg
		}
		if len(res.DeniedActions) > 0 {
			s.deniedActions = formatDeniedActions(res.DeniedActions)
		}
	case "error":
		if msg := decodeErrorMessage(ev.Error); msg != "" {
			s.topErrorMsg = msg
		} else if msg := decodeStringField(ev.Message); msg != "" {
			s.topErrorMsg = msg
		}
	}
}

func formatDeniedActions(raw []json.RawMessage) []string {
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := bytes.TrimSpace(item)
		if len(trimmed) == 0 {
			continue
		}
		var str string
		if json.Unmarshal(trimmed, &str) == nil && str != "" {
			out = append(out, str)
			continue
		}
		var obj struct {
			Tool   string `json:"tool"`
			Name   string `json:"name"`
			Action string `json:"action"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			label := obj.Tool
			if label == "" {
				label = obj.Name
			}
			if label == "" {
				label = obj.Action
			}
			if label != "" {
				if obj.Reason != "" {
					out = append(out, label+": "+obj.Reason)
				} else {
					out = append(out, label)
				}
				continue
			}
		}
		out = append(out, string(trimmed))
	}
	return out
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

type agyEvent struct {
	Event          string          `json:"event"`
	ConversationID string          `json:"conversation_id"`
	Init           json.RawMessage `json:"init"`
	Result         json.RawMessage `json:"result"`
	Message        json.RawMessage `json:"message"`
	Error          json.RawMessage `json:"error"`
}

func (e agyEvent) initConversationID() string {
	if e.ConversationID != "" {
		return e.ConversationID
	}
	if len(e.Init) == 0 {
		return ""
	}
	var inner struct {
		ConversationID string `json:"conversation_id"`
	}
	if json.Unmarshal(e.Init, &inner) == nil {
		return inner.ConversationID
	}
	return ""
}

type agyResult struct {
	ConversationID string            `json:"conversation_id"`
	Status         string            `json:"status"`
	Error          json.RawMessage   `json:"error"`
	DeniedActions  []json.RawMessage `json:"denied_actions"`
}

// parseEventLine strictly decodes a single NDJSON event object. It rejects
// non-objects, trailing tokens, malformed JSON, and missing/non-string "event".
func parseEventLine(line string) (agyEvent, error) {
	dec := json.NewDecoder(strings.NewReader(line))
	tok, err := dec.Token()
	if err != nil {
		return agyEvent{}, fmt.Errorf("invalid JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return agyEvent{}, fmt.Errorf("expected JSON object, got %v", tok)
	}

	dec = json.NewDecoder(strings.NewReader(line))
	var ev agyEvent
	if err := dec.Decode(&ev); err != nil {
		return agyEvent{}, fmt.Errorf("invalid event JSON: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return agyEvent{}, errors.New("unexpected trailing data after JSON object")
	}
	if ev.Event == "" {
		return agyEvent{}, errors.New(`event object lacks string "event" field`)
	}
	return ev, nil
}
