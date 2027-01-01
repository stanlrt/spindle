package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strings"

	"github.com/stanlrt/spindle/internal/jobs"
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

// Usage reads local Codex job logs for session r to extract model name, token
// counts, and any direct cost reported by Codex. It honors ctx cancellation
// and deadlines during lookup and parsing, and fails open with zero Usage, nil
// when state or logs are absent or contain no usage fields.
func (h *harness) Usage(ctx context.Context, r session.Ref) (session.Usage, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return session.Usage{}, err
		}
	}
	if !validSessionID(r.ID) || r.Dir == "" {
		return session.Usage{}, nil
	}
	stateDir, ok, err := stateDirFor(ctx, r.Dir)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return session.Usage{}, err
		}
		return session.Usage{}, nil
	}
	if !ok {
		return session.Usage{}, nil
	}
	st, err := loadDirState(stateDir)
	if err != nil {
		return session.Usage{}, nil
	}

	var (
		model       string
		inSum       int
		outSum      int
		totSum      int
		hasIn       bool
		hasOut      bool
		hasTot      bool
		costSum     float64
		hasCost     bool
		matchedJobs []jobs.Job
		seen        = map[string]bool{}
	)

	if rec, ok := st.sessions[r.ID]; ok {
		model = rec.Model
		if job, ok := st.jobByID[rec.JobID]; ok {
			matchedJobs = append(matchedJobs, job)
			seen[job.ID] = true
		}
	}

	wantStep := resumeStep(r.ID)
	for _, job := range st.jobsList {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return session.Usage{}, err
			}
		}
		if seen[job.ID] || !sameDir(job.Dir, r.Dir) {
			continue
		}
		if owner, ok := st.byJobID[job.ID]; ok && owner != r.ID {
			continue
		}
		if job.Step == wantStep {
			matchedJobs = append(matchedJobs, job)
			seen[job.ID] = true
			continue
		}
		if tid, err := threadIDFromJob(st.jDir, job); err == nil && tid == r.ID {
			matchedJobs = append(matchedJobs, job)
			seen[job.ID] = true
		}
	}

	for _, job := range matchedJobs {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return session.Usage{}, err
			}
		}
		logPath, err := jobLogPath(st.jDir, job)
		if err != nil {
			continue
		}
		u, err := parseCodexLogUsage(ctx, logPath)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return session.Usage{}, err
			}
			continue
		}
		if u.Model != "" {
			model = u.Model
		}
		if u.InputTokens != nil {
			inSum += *u.InputTokens
			hasIn = true
		}
		if u.OutputTokens != nil {
			outSum += *u.OutputTokens
			hasOut = true
		}
		if u.TotalTokens != nil {
			totSum += *u.TotalTokens
			hasTot = true
		}
		if u.CostUSD != nil {
			costSum += *u.CostUSD
			hasCost = true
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
	if hasCost {
		v := costSum
		out.CostUSD = &v
	}
	return out, nil
}

type codexUsagePayload struct {
	InputTokens       *int     `json:"input_tokens"`
	CachedInputTokens *int     `json:"cached_input_tokens"`
	OutputTokens      *int     `json:"output_tokens"`
	TotalTokens       *int     `json:"total_tokens"`
	CostUSD           *float64 `json:"cost_usd"`
}

type codexUsageEvent struct {
	Type         string             `json:"type"`
	Model        string             `json:"model"`
	Usage        *codexUsagePayload `json:"usage"`
	CostUSD      *float64           `json:"cost_usd"`
	TotalCostUSD *float64           `json:"total_cost_usd"`
}

func parseCodexLogUsage(ctx context.Context, path string) (session.Usage, error) {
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
	return parseCodexLogUsageReader(ctx, f)
}

func parseCodexLogUsageReader(ctx context.Context, r io.Reader) (session.Usage, error) {
	var (
		model   string
		inSum   int
		outSum  int
		totSum  int
		hasIn   bool
		hasOut  bool
		hasTot  bool
		costSum float64
		hasCost bool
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
			var ev codexUsageEvent
			if json.Unmarshal([]byte(line), &ev) == nil {
				if ev.Model != "" {
					model = ev.Model
				}
				if ev.Usage != nil {
					if ev.Usage.InputTokens != nil && *ev.Usage.InputTokens >= 0 {
						inSum += *ev.Usage.InputTokens
						hasIn = true
					}
					if ev.Usage.OutputTokens != nil && *ev.Usage.OutputTokens >= 0 {
						outSum += *ev.Usage.OutputTokens
						hasOut = true
					}
					if ev.Usage.TotalTokens != nil && *ev.Usage.TotalTokens >= 0 {
						totSum += *ev.Usage.TotalTokens
						hasTot = true
					}
					if ev.Usage.CostUSD != nil && validCost(*ev.Usage.CostUSD) {
						costSum += *ev.Usage.CostUSD
						hasCost = true
					}
				}
				if ev.CostUSD != nil && validCost(*ev.CostUSD) {
					costSum += *ev.CostUSD
					hasCost = true
				} else if ev.TotalCostUSD != nil && validCost(*ev.TotalCostUSD) {
					costSum += *ev.TotalCostUSD
					hasCost = true
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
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
	if hasCost {
		v := costSum
		out.CostUSD = &v
	}
	return out, nil
}

func validCost(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}
