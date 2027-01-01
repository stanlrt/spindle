package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/stanlrt/spindle/internal/session"
)

var _ session.UsageReporter = (*harness)(nil)

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *contextReader) Read(p []byte) (int, error) {
	if c.ctx != nil {
		if err := c.ctx.Err(); err != nil {
			return 0, err
		}
	}
	return c.r.Read(p)
}

// Usage reads local Claude Code session transcript JSONL files for token
// counts, model name, and any harness-reported cost. It never spawns external
// commands or network calls, honors ctx cancellation/deadlines during lookup
// and parsing, and fails open with zero Usage, nil when the transcript is
// absent or contains no usage fields.
func (h *harness) Usage(ctx context.Context, r session.Ref) (session.Usage, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return session.Usage{}, err
		}
	}
	if !validTranscriptID(r.ID) {
		return session.Usage{}, nil
	}
	path, err := findTranscriptPath(ctx, r.ID, r.Dir)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return session.Usage{}, err
		}
		return session.Usage{}, nil
	}
	if path == "" {
		return session.Usage{}, nil
	}
	u, err := parseTranscriptUsage(ctx, path)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return session.Usage{}, err
		}
		return session.Usage{}, nil
	}
	return u, nil
}

func validTranscriptID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

func claudeConfigDir() string {
	if v := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
}

func findTranscriptPath(ctx context.Context, sessionID, workDir string) (string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	cfgDir := claudeConfigDir()
	if cfgDir == "" {
		return "", nil
	}
	projectsDir := filepath.Join(cfgDir, "projects")
	fileName := sessionID + ".jsonl"

	// Fast path: check encoded workDir slug directly.
	if workDir != "" {
		slug := encodeProjectDir(workDir)
		candidate := filepath.Join(projectsDir, slug, fileName)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate, nil
		}
	}

	// Fallback: scan immediate subdirectories of projects/ for <sessionID>.jsonl.
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		return "", nil
	}
	for _, ent := range entries {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
		if !ent.IsDir() {
			continue
		}
		candidate := filepath.Join(projectsDir, ent.Name(), fileName)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate, nil
		}
	}
	return "", nil
}

func encodeProjectDir(dir string) string {
	clean := filepath.Clean(dir)
	var b strings.Builder
	b.Grow(len(clean))
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

type claudeTokenCounts struct {
	InputTokens              *int `json:"input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	TotalTokens              *int `json:"total_tokens"`
}

type claudeTranscriptLine struct {
	Type         string             `json:"type"`
	Model        string             `json:"model"`
	CostUSD      *float64           `json:"costUSD"`
	CostUSDSnake *float64           `json:"cost_usd"`
	TotalCostUSD *float64           `json:"total_cost_usd"`
	Usage        *claudeTokenCounts `json:"usage"`
	Message      *struct {
		ID    string             `json:"id"`
		Model string             `json:"model"`
		Usage *claudeTokenCounts `json:"usage"`
	} `json:"message"`
}

type msgUsage struct {
	in    int
	out   int
	total int
	hasIn bool
	hasOt bool
	hasTt bool
}

func parseTranscriptUsage(ctx context.Context, path string) (session.Usage, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return session.Usage{}, err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return session.Usage{}, err
	}
	defer f.Close()
	return parseTranscriptUsageReader(ctx, f)
}

func parseTranscriptUsageReader(ctx context.Context, r io.Reader) (session.Usage, error) {
	var (
		model        string
		byMsgID      = map[string]msgUsage{}
		anonIn       int
		anonOut      int
		anonTotal    int
		hasAnonIn    bool
		hasAnonOut   bool
		hasAnonTotal bool
		sumCost      float64
		hasSumCost   bool
		totalCost    *float64
	)

	br := bufio.NewReader(&contextReader{ctx: ctx, r: r})
	for {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return session.Usage{}, err
			}
		}
		chunk, err := br.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return session.Usage{}, err
		}
		line := strings.TrimSpace(string(bytes.TrimRight(chunk, "\r\n")))
		if line != "" && line[0] == '{' {
			var rec claudeTranscriptLine
			if json.Unmarshal([]byte(line), &rec) == nil {
				if rec.Message != nil && rec.Message.Model != "" {
					model = rec.Message.Model
				} else if rec.Model != "" {
					model = rec.Model
				}

				if rec.TotalCostUSD != nil && !math.IsNaN(*rec.TotalCostUSD) && !math.IsInf(*rec.TotalCostUSD, 0) && *rec.TotalCostUSD >= 0 {
					v := *rec.TotalCostUSD
					totalCost = &v
				} else {
					c := rec.CostUSD
					if c == nil {
						c = rec.CostUSDSnake
					}
					if c != nil && !math.IsNaN(*c) && !math.IsInf(*c, 0) && *c >= 0 {
						sumCost += *c
						hasSumCost = true
					}
				}

				var tc *claudeTokenCounts
				var msgID string
				if rec.Message != nil && rec.Message.Usage != nil {
					tc = rec.Message.Usage
					msgID = rec.Message.ID
				} else if rec.Usage != nil {
					tc = rec.Usage
				}
				if tc != nil {
					mu := extractClaudeTokens(tc)
					if mu.hasIn || mu.hasOt || mu.hasTt {
						if msgID != "" {
							byMsgID[msgID] = mu
						} else {
							if mu.hasIn {
								anonIn += mu.in
								hasAnonIn = true
							}
							if mu.hasOt {
								anonOut += mu.out
								hasAnonOut = true
							}
							if mu.hasTt {
								anonTotal += mu.total
								hasAnonTotal = true
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}

	var (
		inSum, outSum, totSum int
		hasIn, hasOut, hasTot bool
	)
	if hasAnonIn {
		inSum += anonIn
		hasIn = true
	}
	if hasAnonOut {
		outSum += anonOut
		hasOut = true
	}
	if hasAnonTotal {
		totSum += anonTotal
		hasTot = true
	}
	for _, mu := range byMsgID {
		if mu.hasIn {
			inSum += mu.in
			hasIn = true
		}
		if mu.hasOt {
			outSum += mu.out
			hasOut = true
		}
		if mu.hasTt {
			totSum += mu.total
			hasTot = true
		}
	}

	out := session.Usage{Model: model}
	if hasIn {
		v := inSum
		out.InputTokens = &v
	}
	if hasOut {
		v := outSum
		out.OutputTokens = &v
	}
	if hasTot {
		v := totSum
		out.TotalTokens = &v
	}
	if totalCost != nil {
		out.CostUSD = totalCost
	} else if hasSumCost {
		v := sumCost
		out.CostUSD = &v
	}
	return out, nil
}

func extractClaudeTokens(tc *claudeTokenCounts) msgUsage {
	var mu msgUsage
	if tc.InputTokens != nil || tc.CacheCreationInputTokens != nil || tc.CacheReadInputTokens != nil {
		mu.hasIn = true
		if tc.InputTokens != nil && *tc.InputTokens > 0 {
			mu.in += *tc.InputTokens
		}
		if tc.CacheCreationInputTokens != nil && *tc.CacheCreationInputTokens > 0 {
			mu.in += *tc.CacheCreationInputTokens
		}
		if tc.CacheReadInputTokens != nil && *tc.CacheReadInputTokens > 0 {
			mu.in += *tc.CacheReadInputTokens
		}
	}
	if tc.OutputTokens != nil && *tc.OutputTokens >= 0 {
		mu.hasOt = true
		mu.out = *tc.OutputTokens
	}
	if tc.TotalTokens != nil && *tc.TotalTokens >= 0 {
		mu.hasTt = true
		mu.total = *tc.TotalTokens
	}
	return mu
}
