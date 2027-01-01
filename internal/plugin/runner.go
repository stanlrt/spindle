package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	// DefaultTimeout bounds any single plugin command invocation.
	DefaultTimeout = 30 * time.Second
	// DefaultMaxOutputBytes caps stdout and stderr per plugin command.
	DefaultMaxOutputBytes int64 = 1 << 20 // 1 MiB
	// DefaultFastTierThreshold is the default full-suite duration threshold
	// above which plugins may propose adding fast tiers.
	DefaultFastTierThreshold = 60 * time.Second
)

// WarningKind classifies a fault isolated from a plugin invocation.
type WarningKind string

const (
	// WarningExecFailed indicates a non-zero exit status or launch error.
	WarningExecFailed WarningKind = "exec_failed"
	// WarningTimeout indicates the plugin exceeded the configured timeout.
	WarningTimeout WarningKind = "timeout"
	// WarningOutputLimit indicates stdout or stderr exceeded MaxOutputBytes.
	WarningOutputLimit WarningKind = "output_limit"
	// WarningInvalidJSON indicates malformed JSON or unknown/forbidden fields.
	WarningInvalidJSON WarningKind = "invalid_json"
	// WarningInvalidOutput indicates valid JSON that violated schema or policy.
	WarningInvalidOutput WarningKind = "invalid_output"
)

// Warning records an isolated fault from a plugin command without crashing the
// caller.
type Warning struct {
	Plugin  string
	Command CommandKind
	Kind    WarningKind
	Message string
}

func (w Warning) String() string {
	return fmt.Sprintf("plugin %s (%s) [%s]: %s", w.Plugin, w.Command, w.Kind, w.Message)
}

// Runner executes plugin commands over JSON stdin/stdout with bounded timeouts
// and output limits.
type Runner struct {
	Timeout           time.Duration
	MaxOutputBytes    int64
	FastTierThreshold time.Duration
	Env               []string
}

func (r Runner) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return DefaultTimeout
}

func (r Runner) maxOutputBytes() int64 {
	if r.MaxOutputBytes > 0 {
		return r.MaxOutputBytes
	}
	return DefaultMaxOutputBytes
}

func (r Runner) fastTierThreshold() time.Duration {
	if r.FastTierThreshold > 0 {
		return r.FastTierThreshold
	}
	return DefaultFastTierThreshold
}

// Tagged declarative items returned by Runner.Enrich.
type (
	PluginSpecSection struct {
		Plugin  string
		Section SpecSection
	}
	PluginReviewQuestion struct {
		Plugin   string
		Question ReviewQuestion
	}
	PluginGateTemplate struct {
		Plugin   string
		Template GateTemplate
	}
	PluginSkillRef struct {
		Plugin string
		Skill  SkillRef
	}
	PluginTaskProposal struct {
		Plugin string
		Task   ProposedTask
		Reason string
	}
	PluginCISnippet struct {
		Plugin  string
		Snippet CISnippet
	}
)

// EnrichResult aggregates validated declarative outputs from all matching
// plugins along with any isolated fault warnings.
type EnrichResult struct {
	Invoked         []string
	SpecSections    []PluginSpecSection
	ReviewQuestions []PluginReviewQuestion
	GateTemplates   []PluginGateTemplate
	Skills          []PluginSkillRef
	ProposedTasks   []PluginTaskProposal
	CISnippets      []PluginCISnippet
	Warnings        []Warning
}

// AffectedResult aggregates affected targets and commands across matching
// adapters. When any matching adapter fails, times out, emits invalid output,
// or explicitly requests it, FullFallback is true so no check is silently
// skipped.
type AffectedResult struct {
	Invoked      []string
	Targets      []string
	Commands     []string
	FullFallback bool
	Reasons      []string
	Warnings     []Warning
}

// FastTierResult aggregates validated fast-tier DAG task proposals across
// matching plugins.
type FastTierResult struct {
	Invoked   []string
	Proposals []PluginTaskProposal
	Warnings  []Warning
}

// PluginAdmitMessage tags a problem or warning returned by a plugin's admit
// command with the plugin's name.
type PluginAdmitMessage struct {
	Plugin  string
	Message string
}

// AdmitResult aggregates declarative problems, warnings, and isolated faults
// returned by matching plugins' admit commands.
type AdmitResult struct {
	Invoked  []string
	Problems []PluginAdmitMessage
	Warnings []PluginAdmitMessage
	Faults   []Warning
}

// Enrich runs the enrich command for every plugin matching req.ChangedPaths
// (falling back to req.RepoFiles when ChangedPaths is empty). Individual plugin
// faults are isolated into EnrichResult.Warnings.
func (r Runner) Enrich(ctx context.Context, plugins []Plugin, req EnrichRequest) (EnrichResult, error) {
	if strings.TrimSpace(req.RepoRoot) == "" {
		return EnrichResult{}, errors.New("repo_root is required")
	}
	if req.APIVersion == 0 {
		req.APIVersion = CurrentAPIVersion
	}
	if req.GateRuntime != nil && req.GateRuntime.ThresholdSeconds <= 0 {
		rt := *req.GateRuntime
		rt.ThresholdSeconds = r.fastTierThreshold().Seconds()
		req.GateRuntime = &rt
	}
	matchPaths := req.ChangedPaths
	if len(matchPaths) == 0 {
		matchPaths = req.RepoFiles
	}
	selected := Select(plugins, matchPaths)

	var out EnrichResult
	for _, p := range selected {
		if _, ok := p.CommandPath(CommandEnrich); !ok {
			continue
		}
		out.Invoked = append(out.Invoked, p.Manifest.Name)
		resp, warn := r.runEnrich(ctx, p, req)
		if warn != nil {
			out.Warnings = append(out.Warnings, *warn)
			continue
		}
		for _, s := range resp.SpecSections {
			out.SpecSections = append(out.SpecSections, PluginSpecSection{Plugin: p.Manifest.Name, Section: s})
		}
		for _, q := range resp.ReviewQuestions {
			out.ReviewQuestions = append(out.ReviewQuestions, PluginReviewQuestion{Plugin: p.Manifest.Name, Question: q})
		}
		for _, tpl := range resp.GateTemplates {
			out.GateTemplates = append(out.GateTemplates, PluginGateTemplate{Plugin: p.Manifest.Name, Template: tpl})
		}
		for _, sk := range resp.Skills {
			out.Skills = append(out.Skills, PluginSkillRef{Plugin: p.Manifest.Name, Skill: sk})
		}
		for _, pt := range resp.ProposedTasks {
			out.ProposedTasks = append(out.ProposedTasks, PluginTaskProposal{Plugin: p.Manifest.Name, Task: pt})
		}
		for _, sn := range resp.CISnippets {
			out.CISnippets = append(out.CISnippets, PluginCISnippet{Plugin: p.Manifest.Name, Snippet: sn})
		}
	}
	return out, nil
}

// EnrichOne invokes a single plugin's enrich command directly and returns any
// fault as an error.
func (r Runner) EnrichOne(ctx context.Context, p Plugin, req EnrichRequest) (EnrichResponse, error) {
	if strings.TrimSpace(req.RepoRoot) == "" {
		return EnrichResponse{}, errors.New("repo_root is required")
	}
	if req.APIVersion == 0 {
		req.APIVersion = CurrentAPIVersion
	}
	if req.GateRuntime != nil && req.GateRuntime.ThresholdSeconds <= 0 {
		rt := *req.GateRuntime
		rt.ThresholdSeconds = r.fastTierThreshold().Seconds()
		req.GateRuntime = &rt
	}
	if _, ok := p.CommandPath(CommandEnrich); !ok {
		return EnrichResponse{}, fmt.Errorf("plugin %q declares no enrich command", p.Manifest.Name)
	}
	resp, warn := r.runEnrich(ctx, p, req)
	if warn != nil {
		return EnrichResponse{}, errors.New(warn.String())
	}
	return resp, nil
}

func (r Runner) runEnrich(ctx context.Context, p Plugin, req EnrichRequest) (EnrichResponse, *Warning) {
	req.Capabilities = filterCapabilities(req.Capabilities, p.Manifest.Requires)
	var resp EnrichResponse
	if warn := r.execJSON(ctx, p, CommandEnrich, req.RepoRoot, req, &resp); warn != nil {
		return EnrichResponse{}, warn
	}
	problems := ValidateEnrichResponse(p.Dir, resp)
	for i, q := range resp.ReviewQuestions {
		for j, capName := range q.Capabilities {
			if !slices.Contains(p.Manifest.Requires, capName) {
				problems = append(problems, Problem{
					File: "enrich",
					Key:  fmt.Sprintf("review_questions[%d].capabilities[%d]", i, j),
					Rule: fmt.Sprintf("capability %q is not declared in plugin.toml requires", capName),
					Fix:  fmt.Sprintf("add %q to requires in plugin.toml or remove it from this review question", capName),
				})
			}
		}
	}
	if len(problems) > 0 {
		return EnrichResponse{}, &Warning{
			Plugin:  p.Manifest.Name,
			Command: CommandEnrich,
			Kind:    WarningInvalidOutput,
			Message: joinProblems(problems),
		}
	}
	return resp, nil
}

func filterCapabilities(all map[string]string, required []string) map[string]string {
	if len(all) == 0 || len(required) == 0 {
		return nil
	}
	var filtered map[string]string
	for _, capName := range required {
		if val := strings.TrimSpace(all[capName]); val != "" {
			if filtered == nil {
				filtered = make(map[string]string)
			}
			filtered[capName] = val
		}
	}
	return filtered
}

// Affected runs the affected command for every plugin matching
// req.ChangedPaths. If any matching adapter crashes, exits non-zero, times
// out, exceeds the output cap, or emits invalid JSON/output, FullFallback is
// forced to true with a structured warning so checks are never silently skipped.
func (r Runner) Affected(ctx context.Context, plugins []Plugin, req AffectedRequest) AffectedResult {
	if req.APIVersion == 0 {
		req.APIVersion = CurrentAPIVersion
	}
	if strings.TrimSpace(req.RepoRoot) == "" {
		return AffectedResult{
			FullFallback: true,
			Reasons:      []string{"repo_root is missing"},
			Warnings: []Warning{{
				Command: CommandAffected,
				Kind:    WarningInvalidOutput,
				Message: "repo_root is required; falling back to full verification",
			}},
		}
	}

	selected := Select(plugins, req.ChangedPaths)
	var out AffectedResult
	targetSet := map[string]bool{}
	cmdSet := map[string]bool{}

	for _, p := range selected {
		if _, ok := p.CommandPath(CommandAffected); !ok {
			continue
		}
		out.Invoked = append(out.Invoked, p.Manifest.Name)
		var resp AffectedResponse
		if warn := r.execJSON(ctx, p, CommandAffected, req.RepoRoot, req, &resp); warn != nil {
			out.FullFallback = true
			out.Warnings = append(out.Warnings, *warn)
			out.Reasons = append(out.Reasons, fmt.Sprintf("%s failed (%s); falling back to full", p.Manifest.Name, warn.Kind))
			continue
		}
		if problems := ValidateAffectedResponse(resp); len(problems) > 0 {
			warn := Warning{
				Plugin:  p.Manifest.Name,
				Command: CommandAffected,
				Kind:    WarningInvalidOutput,
				Message: joinProblems(problems),
			}
			out.FullFallback = true
			out.Warnings = append(out.Warnings, warn)
			out.Reasons = append(out.Reasons, fmt.Sprintf("%s returned invalid output; falling back to full", p.Manifest.Name))
			continue
		}
		if resp.Full {
			out.FullFallback = true
			reason := resp.Reason
			if reason == "" {
				reason = p.Manifest.Name + " requested full run"
			}
			out.Reasons = append(out.Reasons, reason)
			continue
		}
		for _, t := range resp.Targets {
			if !targetSet[t] {
				targetSet[t] = true
				out.Targets = append(out.Targets, t)
			}
		}
		for _, c := range resp.Commands {
			if !cmdSet[c] {
				cmdSet[c] = true
				out.Commands = append(out.Commands, c)
			}
		}
	}

	slices.Sort(out.Targets)
	slices.Sort(out.Commands)
	return out
}

// ProposeFastTiers runs propose_fast_tiers for every plugin matching repoFiles.
// When req.ThresholdSeconds <= 0, it defaults to Runner.FastTierThreshold (60s).
func (r Runner) ProposeFastTiers(ctx context.Context, plugins []Plugin, repoFiles []string, req FastTierRequest) (FastTierResult, error) {
	if strings.TrimSpace(req.RepoRoot) == "" {
		return FastTierResult{}, errors.New("repo_root is required")
	}
	if req.APIVersion == 0 {
		req.APIVersion = CurrentAPIVersion
	}
	if req.ThresholdSeconds <= 0 {
		req.ThresholdSeconds = r.fastTierThreshold().Seconds()
	}

	selected := Select(plugins, repoFiles)
	var out FastTierResult
	for _, p := range selected {
		if _, ok := p.CommandPath(CommandProposeFastTiers); !ok {
			continue
		}
		out.Invoked = append(out.Invoked, p.Manifest.Name)
		resp, warn := r.runProposeFastTiers(ctx, p, req)
		if warn != nil {
			out.Warnings = append(out.Warnings, *warn)
			continue
		}
		if resp.ProposedTask != nil {
			out.Proposals = append(out.Proposals, PluginTaskProposal{
				Plugin: p.Manifest.Name,
				Task:   *resp.ProposedTask,
				Reason: resp.Reason,
			})
		}
	}

	slices.SortFunc(out.Proposals, func(a, b PluginTaskProposal) int {
		if c := cmp.Compare(a.Plugin, b.Plugin); c != 0 {
			return c
		}
		return cmp.Compare(a.Task.ID, b.Task.ID)
	})
	return out, nil
}

// ProposeFastTiersOne invokes a single plugin's propose_fast_tiers command.
func (r Runner) ProposeFastTiersOne(ctx context.Context, p Plugin, req FastTierRequest) (FastTierResponse, error) {
	if strings.TrimSpace(req.RepoRoot) == "" {
		return FastTierResponse{}, errors.New("repo_root is required")
	}
	if req.APIVersion == 0 {
		req.APIVersion = CurrentAPIVersion
	}
	if req.ThresholdSeconds <= 0 {
		req.ThresholdSeconds = r.fastTierThreshold().Seconds()
	}
	if _, ok := p.CommandPath(CommandProposeFastTiers); !ok {
		return FastTierResponse{}, fmt.Errorf("plugin %q declares no propose_fast_tiers command", p.Manifest.Name)
	}
	resp, warn := r.runProposeFastTiers(ctx, p, req)
	if warn != nil {
		return FastTierResponse{}, errors.New(warn.String())
	}
	return resp, nil
}

func (r Runner) runProposeFastTiers(ctx context.Context, p Plugin, req FastTierRequest) (FastTierResponse, *Warning) {
	var resp FastTierResponse
	if warn := r.execJSON(ctx, p, CommandProposeFastTiers, req.RepoRoot, req, &resp); warn != nil {
		return FastTierResponse{}, warn
	}
	if problems := ValidateFastTierResponse(resp); len(problems) > 0 {
		return FastTierResponse{}, &Warning{
			Plugin:  p.Manifest.Name,
			Command: CommandProposeFastTiers,
			Kind:    WarningInvalidOutput,
			Message: joinProblems(problems),
		}
	}
	return resp, nil
}

// Admit runs the admit command for every plugin matching matchPaths (falling
// back to req.Touches when matchPaths is empty). Individual plugin faults are
// isolated into AdmitResult.Faults.
func (r Runner) Admit(ctx context.Context, plugins []Plugin, matchPaths []string, req AdmitRequest) (AdmitResult, error) {
	if strings.TrimSpace(req.RepoRoot) == "" {
		return AdmitResult{}, errors.New("repo_root is required")
	}
	if req.APIVersion == 0 {
		req.APIVersion = CurrentAPIVersion
	}
	if len(matchPaths) == 0 {
		matchPaths = req.Touches
	}
	selected := Select(plugins, matchPaths)

	var out AdmitResult
	for _, p := range selected {
		if _, ok := p.CommandPath(CommandAdmit); !ok {
			continue
		}
		out.Invoked = append(out.Invoked, p.Manifest.Name)
		resp, fault := r.runAdmit(ctx, p, req)
		if fault != nil {
			out.Faults = append(out.Faults, *fault)
			continue
		}
		for _, prob := range resp.Problems {
			out.Problems = append(out.Problems, PluginAdmitMessage{Plugin: p.Manifest.Name, Message: strings.TrimSpace(prob)})
		}
		for _, warn := range resp.Warnings {
			out.Warnings = append(out.Warnings, PluginAdmitMessage{Plugin: p.Manifest.Name, Message: strings.TrimSpace(warn)})
		}
	}
	return out, nil
}

// AdmitOne invokes a single plugin's admit command directly and returns any
// fault as an error.
func (r Runner) AdmitOne(ctx context.Context, p Plugin, req AdmitRequest) (AdmitResponse, error) {
	if strings.TrimSpace(req.RepoRoot) == "" {
		return AdmitResponse{}, errors.New("repo_root is required")
	}
	if req.APIVersion == 0 {
		req.APIVersion = CurrentAPIVersion
	}
	if _, ok := p.CommandPath(CommandAdmit); !ok {
		return AdmitResponse{}, fmt.Errorf("plugin %q declares no admit command", p.Manifest.Name)
	}
	resp, fault := r.runAdmit(ctx, p, req)
	if fault != nil {
		return AdmitResponse{}, errors.New(fault.String())
	}
	return resp, nil
}

func (r Runner) runAdmit(ctx context.Context, p Plugin, req AdmitRequest) (AdmitResponse, *Warning) {
	req.Capabilities = filterCapabilities(req.Capabilities, p.Manifest.Requires)
	var resp AdmitResponse
	if warn := r.execJSON(ctx, p, CommandAdmit, req.RepoRoot, req, &resp); warn != nil {
		return AdmitResponse{}, warn
	}
	if problems := ValidateAdmitResponse(resp); len(problems) > 0 {
		return AdmitResponse{}, &Warning{
			Plugin:  p.Manifest.Name,
			Command: CommandAdmit,
			Kind:    WarningInvalidOutput,
			Message: joinProblems(problems),
		}
	}
	return resp, nil
}

func (r Runner) execJSON(ctx context.Context, p Plugin, kind CommandKind, repoRoot string, req any, resp any) *Warning {
	cmdPath, ok := p.CommandPath(kind)
	if !ok {
		return &Warning{
			Plugin:  p.Manifest.Name,
			Command: kind,
			Kind:    WarningExecFailed,
			Message: "command not declared",
		}
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return &Warning{
			Plugin:  p.Manifest.Name,
			Command: kind,
			Kind:    WarningInvalidOutput,
			Message: fmt.Sprintf("marshal request: %v", err),
		}
	}
	payload = append(payload, '\n')

	timeout := r.timeout()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	overflowCtx, overflowCancel := context.WithCancel(runCtx)
	defer overflowCancel()

	var (
		overflowed   atomic.Bool
		overflowOnce sync.Once
	)
	onOverflow := func() {
		overflowed.Store(true)
		overflowOnce.Do(overflowCancel)
	}

	cmd := exec.CommandContext(overflowCtx, cmdPath)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"SPINDLE_PLUGIN_NAME="+p.Manifest.Name,
		"SPINDLE_PLUGIN_DIR="+p.Dir,
		"SPINDLE_REPO_ROOT="+repoRoot,
	)
	cmd.Env = append(cmd.Env, r.Env...)
	cmd.Stdin = bytes.NewReader(payload)

	limit := r.maxOutputBytes()
	stdout := &limitedBuffer{limit: limit, onOverflow: onOverflow}
	stderr := &limitedBuffer{limit: limit, onOverflow: onOverflow}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	configureProcessGroup(cmd)
	cmd.Cancel = func() error {
		killProcessGroup(cmd)
		return nil
	}
	cmd.WaitDelay = 2 * time.Second

	waitErr := cmd.Run()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		killProcessGroup(cmd)
	}
	if overflowed.Load() || stdout.overflowed || stderr.overflowed {
		return &Warning{
			Plugin:  p.Manifest.Name,
			Command: kind,
			Kind:    WarningOutputLimit,
			Message: fmt.Sprintf("command output exceeded %d bytes", limit),
		}
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return &Warning{
			Plugin:  p.Manifest.Name,
			Command: kind,
			Kind:    WarningTimeout,
			Message: fmt.Sprintf("command timed out after %s", timeout),
		}
	}
	if runCtx.Err() != nil {
		return &Warning{
			Plugin:  p.Manifest.Name,
			Command: kind,
			Kind:    WarningExecFailed,
			Message: fmt.Sprintf("command canceled: %v", runCtx.Err()),
		}
	}

	if waitErr != nil {
		msg := waitErr.Error()
		if errText := strings.TrimSpace(stderr.buf.String()); errText != "" {
			errText = truncateUTF8(errText, 240)
			msg = fmt.Sprintf("%s: %s", msg, errText)
		}
		return &Warning{
			Plugin:  p.Manifest.Name,
			Command: kind,
			Kind:    WarningExecFailed,
			Message: msg,
		}
	}

	if err := decodeStrictJSON(stdout.buf.Bytes(), resp); err != nil {
		return &Warning{
			Plugin:  p.Manifest.Name,
			Command: kind,
			Kind:    WarningInvalidJSON,
			Message: err.Error(),
		}
	}
	return nil
}

type limitedBuffer struct {
	limit      int64
	written    int64
	overflowed bool
	onOverflow func()
	buf        bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.overflowed {
		return len(p), nil
	}
	rem := b.limit - b.written
	if int64(len(p)) > rem {
		if rem > 0 {
			_, _ = b.buf.Write(p[:rem])
			b.written += rem
		}
		b.overflowed = true
		if b.onOverflow != nil {
			b.onOverflow()
		}
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	b.written += int64(len(p))
	return len(p), nil
}

func truncateUTF8(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i] + "..."
		}
		n++
	}
	return s
}

func joinProblems(problems []Problem) string {
	parts := make([]string, len(problems))
	for i, p := range problems {
		parts[i] = p.Error()
	}
	return strings.Join(parts, "; ")
}
