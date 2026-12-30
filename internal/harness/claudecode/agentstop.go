package claudecode

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/stanlrt/spindle/internal/state"
)

// maxTranscriptLine bounds one transcript line; tool results make lines long.
// It is a var so tests can lower it; readTranscript reads it at scan time.
var maxTranscriptLine = 64 << 20

// AgentStop decodes a Claude Code SubagentStop payload and its transcript.
// The step is the first line of the first user message; the token counts sum
// the usage of the assistant messages. background is always empty: the
// payload does not list background jobs (UNVERIFIED). ok is false when the
// payload, the transcript or the step cannot be read.
func AgentStop(payload []byte) (step, agentID string, f state.StepFacts, background []string, ok bool) {
	var in struct {
		AgentID        string `json:"agent_id"`
		TranscriptPath string `json:"agent_transcript_path"`
	}
	if json.Unmarshal(payload, &in) != nil || in.AgentID == "" || in.TranscriptPath == "" {
		return "", "", state.StepFacts{}, nil, false
	}
	file, err := os.Open(in.TranscriptPath)
	if err != nil {
		return "", "", state.StepFacts{}, nil, false
	}
	defer file.Close()
	step, input, output, err := readTranscript(file)
	if err != nil || step == "" {
		return "", "", state.StepFacts{}, nil, false
	}
	f = state.StepFacts{AgentID: in.AgentID, InputTokens: &input, OutputTokens: &output}
	return step, in.AgentID, f, nil, true
}

type transcriptLine struct {
	Type    string `json:"type"`
	Message struct {
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Usage   struct {
			Input         int `json:"input_tokens"`
			CacheCreation int `json:"cache_creation_input_tokens"`
			CacheRead     int `json:"cache_read_input_tokens"`
			Output        int `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// readTranscript scans a JSONL transcript. Lines that do not parse are skipped.
func readTranscript(r io.Reader) (step string, input, output int, err error) {
	sc := bufio.NewScanner(r)
	// The initial buffer must not exceed the cap: bufio.Scanner accepts tokens
	// up to the larger of the max and the initial capacity.
	sc.Buffer(make([]byte, 0, min(64<<10, maxTranscriptLine)), maxTranscriptLine)
	seenUser := false
	// Claude Code writes one API message as several lines that all carry the
	// same usage: the last record of a message id wins.
	type usage struct{ in, out int }
	byID := map[string]usage{}
	for sc.Scan() {
		var l transcriptLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		role := l.Message.Role
		if role == "" {
			role = l.Type
		}
		switch role {
		case "user":
			if !seenUser {
				seenUser = true
				step = firstLine(messageText(l.Message.Content))
			}
		case "assistant":
			u := l.Message.Usage
			cur := usage{u.Input + u.CacheCreation + u.CacheRead, u.Output}
			if l.Message.ID == "" {
				input += cur.in
				output += cur.out
			} else {
				byID[l.Message.ID] = cur
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", 0, 0, err
	}
	for _, u := range byID {
		input += u.in
		output += u.out
	}
	if !seenUser {
		return "", 0, 0, errors.New("claudecode: transcript has no user message")
	}
	return step, input, output, nil
}

// messageText returns message content given as a string or as parts; only
// text parts count.
func messageText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	for _, p := range parts {
		if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
			return p.Text
		}
	}
	return ""
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}
