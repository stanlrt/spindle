package agy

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

// Usage reads local agy job logs for session r to extract model name, token
// counts, and any direct cost reported by agy. It honors ctx cancellation and
// deadlines during lookup and parsing, and fails open with zero Usage, nil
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
		if cid, err := conversationIDFromJob(st.jDir, job); err == nil && cid == r.ID {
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
		u, err := parseAgyLogUsage(ctx, logPath)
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

type agyUsagePayload struct {
	InputTokens      *int     `json:"input_tokens"`
	PromptTokens     *int     `json:"prompt_tokens"`
	OutputTokens     *int     `json:"output_tokens"`
	CompletionTokens *int     `json:"completion_tokens"`
	TotalTokens      *int     `json:"total_tokens"`
	CostUSD          *float64 `json:"cost_usd"`
	TotalCostUSD     *float64 `json:"total_cost_usd"`
}

type agyUsageEvent struct {
	Event string `json:"event"`
	Model string `json:"model"`
	Init  *struct {
		Model string `json:"model"`
	} `json:"init"`
	Result *struct {
		Model        string           `json:"model"`
		Usage        *agyUsagePayload `json:"usage"`
		Stats        *agyUsagePayload `json:"stats"`
		CostUSD      *float64         `json:"cost_usd"`
		TotalCostUSD *float64         `json:"total_cost_usd"`
	} `json:"result"`
	Usage        *agyUsagePayload `json:"usage"`
	CostUSD      *float64         `json:"cost_usd"`
	TotalCostUSD *float64         `json:"total_cost_usd"`
}

func parseAgyLogUsage(ctx context.Context, path string) (session.Usage, error) {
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
	return parseAgyLogUsageReader(ctx, f)
}

func parseAgyLogUsageReader(ctx context.Context, r io.Reader) (session.Usage, error) {
	var (
		model       string
		resultUsage *session.Usage
		inSum       int
		outSum      int
		totSum      int
		hasIn       bool
		hasOut      bool
		hasTot      bool
		costSum     float64
		hasCost     bool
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
			var ev agyUsageEvent
			if json.Unmarshal([]byte(line), &ev) == nil {
				if ev.Model != "" {
					model = ev.Model
				}
				if ev.Init != nil && ev.Init.Model != "" {
					model = ev.Init.Model
				}
				if ev.Result != nil {
					if ev.Result.Model != "" {
						model = ev.Result.Model
					}
					p := ev.Result.Usage
					if p == nil {
						p = ev.Result.Stats
					}
					ru := extractAgyPayload(p, ev.Result.CostUSD, ev.Result.TotalCostUSD)
					if ru.InputTokens != nil || ru.OutputTokens != nil || ru.TotalTokens != nil || ru.CostUSD != nil {
						resultUsage = &ru
					}
				}
				if ev.Usage != nil || ev.CostUSD != nil || ev.TotalCostUSD != nil {
					eu := extractAgyPayload(ev.Usage, ev.CostUSD, ev.TotalCostUSD)
					if eu.InputTokens != nil {
						inSum += *eu.InputTokens
						hasIn = true
					}
					if eu.OutputTokens != nil {
						outSum += *eu.OutputTokens
						hasOut = true
					}
					if eu.TotalTokens != nil {
						totSum += *eu.TotalTokens
						hasTot = true
					}
					if eu.CostUSD != nil {
						costSum += *eu.CostUSD
						hasCost = true
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}

	// Prefer the authoritative result event usage when present so we never
	// double-count per-message deltas and a final summary in the same log.
	if resultUsage != nil {
		resultUsage.Model = model
		return *resultUsage, nil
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

func extractAgyPayload(p *agyUsagePayload, cost, totalCost *float64) session.Usage {
	var u session.Usage
	if p != nil {
		in := p.InputTokens
		if in == nil {
			in = p.PromptTokens
		}
		if in != nil && *in >= 0 {
			v := *in
			u.InputTokens = &v
		}
		out := p.OutputTokens
		if out == nil {
			out = p.CompletionTokens
		}
		if out != nil && *out >= 0 {
			v := *out
			u.OutputTokens = &v
		}
		if p.TotalTokens != nil && *p.TotalTokens >= 0 {
			v := *p.TotalTokens
			u.TotalTokens = &v
		}
		if p.TotalCostUSD != nil && validAgyCost(*p.TotalCostUSD) {
			v := *p.TotalCostUSD
			u.CostUSD = &v
		} else if p.CostUSD != nil && validAgyCost(*p.CostUSD) {
			v := *p.CostUSD
			u.CostUSD = &v
		}
	}
	if u.CostUSD == nil {
		if totalCost != nil && validAgyCost(*totalCost) {
			v := *totalCost
			u.CostUSD = &v
		} else if cost != nil && validAgyCost(*cost) {
			v := *cost
			u.CostUSD = &v
		}
	}
	return u
}

func validAgyCost(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}
