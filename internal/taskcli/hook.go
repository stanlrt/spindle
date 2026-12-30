package taskcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/nudge"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/taskstatus"
	"github.com/stanlrt/spindle/internal/workspace"
)

const (
	hookPostToolUse      = "post-tool-use"
	hookUserPromptSubmit = "user-prompt-submit"
	nudgeTokensEnv       = "SPINDLE_NUDGE_TOKENS"
)

// hook runs in every session of the harness, whatever its folder. A harness
// takes the exit code 2 as a refusal, so only the stop and pre-tool-use hooks
// in a task worktree return it. In a task worktree, session-start returns 3 so
// hooks/run-hook suppresses using-spindle. post-tool-use and user-prompt-submit
// are strictly advisory and always return 0 (fail-open). Every other fault is
// 1, which stops nobody.
func (c *call) hook() int {
	if len(c.args) == 1 && (c.args[0] == "-h" || c.args[0] == "--help") {
		c.say("usage: %s", hookUsage)
		return ok
	}
	if len(c.args) != 1 || (c.args[0] != session.HookStart &&
		c.args[0] != session.HookStop &&
		c.args[0] != session.HookPreToolUse &&
		c.args[0] != hookPostToolUse &&
		c.args[0] != hookUserPromptSubmit) {
		fmt.Fprintf(c.stderr, "spindle: hook %s is not known\nusage: %s\n", strings.Join(c.args, " "), hookUsage)
		return failed
	}
	in := c.stdin
	if in == nil {
		in = os.Stdin
	}
	payload, err := io.ReadAll(in)
	if err != nil {
		if c.args[0] == hookPostToolUse || c.args[0] == hookUserPromptSubmit {
			return ok
		}
		return c.failHook(err)
	}
	switch c.args[0] {
	case hookUserPromptSubmit:
		c.hookUserPromptSubmit(payload)
		return ok
	case hookPostToolUse:
		c.hookPostToolUse(payload)
		return ok
	}
	r, err := c.open()
	if errors.As(err, new(*exec.ExitError)) {
		return ok // git says that this is no repository
	}
	if err != nil {
		return c.failHook(err)
	}
	switch c.args[0] {
	case session.HookStart:
		text, err := r.SessionStart(c.ctx, payload)
		if errors.Is(err, dispatch.ErrNoTask) {
			text, err = c.greeting(r)
			if err != nil {
				return c.failHook(err)
			}
			fmt.Fprint(c.stdout, text)
			return ok
		}
		if err != nil {
			return c.failHook(err)
		}
		fmt.Fprint(c.stdout, text)
		return inTask
	case session.HookPreToolUse:
		cmd := extractHookCommand(payload)
		refusal, err := r.PreToolUse(c.ctx, os.Getenv, cmd, payload)
		switch {
		case errors.Is(err, dispatch.ErrNoTask):
			return ok
		case err != nil:
			return c.failHook(err)
		case refusal != "":
			fmt.Fprintln(c.stderr, refusal)
			return refused
		}
		return ok
	}
	refusal, err := r.Stop(c.ctx, payload)
	switch {
	case errors.Is(err, dispatch.ErrNoTask):
		return ok
	case err != nil:
		return c.failHook(err)
	case refusal != "":
		fmt.Fprint(c.stderr, refusal)
		return refused
	}
	return ok
}

type nudgeHookPayload struct {
	SessionID    string          `json:"session_id"`
	Cwd          string          `json:"cwd"`
	AgentID      string          `json:"agent_id"`
	ToolName     string          `json:"tool_name"`
	Command      string          `json:"command"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
	ToolOutput   json.RawMessage `json:"tool_output"`
	Bytes        int             `json:"bytes"`
}

type postToolUseOutput struct {
	HookSpecificOutput postToolUseSpecificOutput `json:"hookSpecificOutput"`
}

type postToolUseSpecificOutput struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

// hookUserPromptSubmit resets per-message orchestrator nudge counters and
// records the delegation outcome of the previous message. It always fails open.
func (c *call) hookUserPromptSubmit(payload []byte) {
	var doc nudgeHookPayload
	if len(bytes.TrimSpace(payload)) == 0 || json.Unmarshal(payload, &doc) != nil {
		return
	}
	if strings.TrimSpace(doc.AgentID) != "" {
		return
	}
	sessionID := hookSessionID(doc.SessionID)
	if sessionID == "" {
		return
	}
	tracker, _, _, ok := c.openNudgeTracker(doc.Cwd)
	if !ok {
		return
	}
	_ = tracker.OnUserMessage(sessionID)
}

// hookPostToolUse tracks orchestrator read tokens, edits, and delegations, and
// emits non-blocking Claude Code PostToolUse additionalContext JSON when a
// steering advisory triggers. It always fails open.
func (c *call) hookPostToolUse(payload []byte) {
	var doc nudgeHookPayload
	if len(bytes.TrimSpace(payload)) == 0 || json.Unmarshal(payload, &doc) != nil {
		return
	}
	if strings.TrimSpace(doc.AgentID) != "" {
		return
	}
	sessionID := hookSessionID(doc.SessionID)
	if sessionID == "" {
		return
	}
	obs, ok := observationFromPayload(doc)
	if !ok {
		return
	}
	tracker, repoRoot, workDir, ok := c.openNudgeTracker(doc.Cwd)
	if !ok {
		return
	}
	if obs.Path != "" {
		if !filepath.IsAbs(obs.Path) {
			obs.Path = filepath.Join(workDir, obs.Path)
		}
		obs.Path = resolvePathForRepo(repoRoot, obs.Path)
	} else {
		switch strings.ToLower(strings.TrimSpace(doc.ToolName)) {
		case "glob", "grep":
			obs.Path = resolvePathForRepo(repoRoot, workDir)
		}
	}
	decision, err := tracker.OnObservation(sessionID, obs)
	if err != nil || !decision.Steer || decision.Message == "" {
		return
	}
	out := postToolUseOutput{
		HookSpecificOutput: postToolUseSpecificOutput{
			HookEventName:     "PostToolUse",
			AdditionalContext: decision.Message,
		},
	}
	if data, err := json.Marshal(out); err == nil {
		_, _ = c.stdout.Write(append(data, '\n'))
	}
}

func hookSessionID(fromPayload string) string {
	if sid := strings.TrimSpace(fromPayload); sid != "" {
		return sid
	}
	return strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID"))
}

func (c *call) openNudgeTracker(cwd string) (*nudge.Tracker, string, string, bool) {
	// Fast-path suppression via SPINDLE_ROLE without spawning any git subprocess.
	if envRole, ok := roleFromEnv(); ok && !envRole.AllowsNudge() {
		return nil, "", "", false
	}
	dir := "."
	if candidate := strings.TrimSpace(cwd); candidate != "" {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			dir = candidate
		}
	}
	workDir, err := filepath.Abs(dir)
	if err != nil {
		workDir = dir
	}
	repo, err := gitx.Open(workDir)
	if err != nil {
		return nil, "", "", false
	}
	role := detectSessionRole(c.ctx, repo)
	if !role.AllowsNudge() {
		return nil, "", "", false
	}
	tokens := resolveNudgeTokens(repo.Root)
	if tokens <= 0 {
		return nil, "", "", false
	}
	commonDir, err := repo.Git(c.ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || commonDir == "" {
		return nil, "", "", false
	}
	cfg := nudge.DefaultConfig(role)
	cfg.RepoRoot = repo.Root
	cfg.NudgeTokens = tokens
	var opts []nudge.Option
	if c.options.Now != nil {
		opts = append(opts, nudge.WithClock(c.options.Now))
	}
	tracker, err := nudge.NewTracker(filepath.Join(commonDir, "spindle"), cfg, opts...)
	if err != nil {
		return nil, "", "", false
	}
	return tracker, repo.Root, workDir, true
}

func roleFromEnv() (nudge.Role, bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SPINDLE_ROLE"))) {
	case string(nudge.RoleBuilder):
		return nudge.RoleBuilder, true
	case string(nudge.RoleReviewer):
		return nudge.RoleReviewer, true
	default:
		return "", false
	}
}

// detectSessionRole inspects SPINDLE_ROLE and <worktreeRoot>/.spindle/attempt.json
// (walking superproject roots if inside a git submodule) to classify builder
// and reviewer sessions. Sessions without a worker marker are orchestrators.
func detectSessionRole(ctx context.Context, repo *gitx.Repo) nudge.Role {
	if envRole, ok := roleFromEnv(); ok {
		return envRole
	}
	if role, found := roleFromAttemptFile(repo.Root); found {
		return role
	}
	// Only inspect superprojects when .git is a file (submodule or linked
	// worktree), avoiding extra git subprocesses in normal main checkouts.
	cur := repo
	for range 8 {
		info, err := os.Stat(filepath.Join(cur.Root, ".git"))
		if err != nil || info.IsDir() {
			break
		}
		super, err := cur.Git(ctx, "rev-parse", "--show-superproject-working-tree")
		if err != nil || super == "" || super == cur.Root {
			break
		}
		if role, found := roleFromAttemptFile(super); found {
			return role
		}
		cur = &gitx.Repo{Root: super}
	}
	return nudge.RoleOrchestrator
}

func roleFromAttemptFile(worktreeRoot string) (nudge.Role, bool) {
	path := filepath.Join(worktreeRoot, workspace.Dir, "attempt.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	if err != nil {
		return nudge.RoleBuilder, true
	}
	var a struct {
		Task string `json:"task"`
		Role string `json:"role"`
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return nudge.RoleBuilder, true
	}
	switch strings.ToLower(strings.TrimSpace(a.Role)) {
	case string(nudge.RoleBuilder):
		return nudge.RoleBuilder, true
	case string(nudge.RoleReviewer):
		return nudge.RoleReviewer, true
	case string(nudge.RoleOrchestrator):
		return nudge.RoleOrchestrator, true
	default:
		if strings.TrimSpace(a.Task) != "" {
			return nudge.RoleBuilder, true
		}
		return nudge.RoleOrchestrator, true
	}
}

type nudgeControlTOML struct {
	Profile  string `toml:"profile"`
	Profiles map[string]struct {
		Executor    string `toml:"executor"`
		NudgeTokens *int   `toml:"nudge_tokens"`
	} `toml:"profiles"`
}

// resolveNudgeTokens returns the configured orchestrator read-token threshold
// (0 disables nudges). Precedence: SPINDLE_NUDGE_TOKENS env var, then
// docs/spindle/control.toml ([profiles.<active>].nudge_tokens, or 0 when the
// active profile uses executor = "small"), then nudge.DefaultNudgeTokens.
func resolveNudgeTokens(repoRoot string) int {
	if raw := strings.TrimSpace(os.Getenv(nudgeTokensEnv)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			if n <= 0 {
				return 0
			}
			return n
		}
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "docs", "spindle", "control.toml"))
	if err == nil && len(data) > 0 {
		var doc nudgeControlTOML
		if _, err := toml.Decode(string(data), &doc); err == nil {
			prof := strings.TrimSpace(doc.Profile)
			if prof == "" {
				prof = "big"
			}
			if p, ok := doc.Profiles[prof]; ok {
				if p.NudgeTokens != nil {
					if *p.NudgeTokens <= 0 {
						return 0
					}
					return *p.NudgeTokens
				}
				if strings.EqualFold(strings.TrimSpace(p.Executor), "small") {
					return 0
				}
			}
		}
	}
	return nudge.DefaultNudgeTokens
}

func observationFromPayload(doc nudgeHookPayload) (nudge.Observation, bool) {
	var input struct {
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
		Command      string `json:"command"`
	}
	if len(doc.ToolInput) > 0 {
		_ = json.Unmarshal(doc.ToolInput, &input)
	}
	filePath := strings.TrimSpace(input.FilePath)
	if filePath == "" {
		filePath = strings.TrimSpace(input.Path)
	}
	if filePath == "" {
		filePath = strings.TrimSpace(input.NotebookPath)
	}
	command := strings.TrimSpace(input.Command)
	if command == "" {
		command = strings.TrimSpace(doc.Command)
	}
	respRaw := doc.ToolResponse
	if len(bytes.TrimSpace(respRaw)) == 0 {
		respRaw = doc.ToolOutput
	}
	switch strings.ToLower(strings.TrimSpace(doc.ToolName)) {
	case "read", "glob", "grep":
		return nudge.Observation{
			Kind:    nudge.ObsRead,
			Path:    filePath,
			Content: extractResponseText(respRaw),
			Bytes:   doc.Bytes,
		}, true
	case "bash":
		return nudge.Observation{
			Kind:    nudge.ObsCommand,
			Command: command,
			Content: extractResponseText(respRaw),
			Bytes:   doc.Bytes,
		}, true
	case "webfetch", "websearch":
		return nudge.Observation{
			Kind:    nudge.ObsWeb,
			Content: extractResponseText(respRaw),
			Bytes:   doc.Bytes,
		}, true
	case "edit", "write", "multiedit", "notebookedit":
		return nudge.Observation{
			Kind: nudge.ObsEdit,
			Path: filePath,
		}, true
	case "agent", "task":
		return nudge.Observation{
			Kind: nudge.ObsDelegate,
		}, true
	default:
		return nudge.Observation{}, false
	}
}

func extractResponseText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		return s
	}
	var v any
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return ""
	}
	var parts []string
	collectStrings(v, &parts)
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("[]")) {
		return ""
	}
	return string(trimmed)
}

func collectStrings(v any, out *[]string) {
	switch x := v.(type) {
	case string:
		if x != "" {
			*out = append(*out, x)
		}
	case []any:
		for _, elem := range x {
			collectStrings(elem, out)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			collectStrings(x[k], out)
		}
	}
}

// resolvePathForRepo resolves symlinks in an absolute path when needed so paths
// inside symlinked checkouts match git's canonical repoRoot.
func resolvePathForRepo(repoRoot, p string) string {
	if repoRoot == "" || !filepath.IsAbs(p) {
		return p
	}
	if rel, err := filepath.Rel(repoRoot, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return p
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(parent, filepath.Base(p))
	}
	return p
}

// extractHookCommand pulls tool_input.command or top-level command from a
// PreToolUse JSON payload when present.
func extractHookCommand(payload []byte) string {
	var doc struct {
		Command   string `json:"command"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return ""
	}
	if doc.ToolInput.Command != "" {
		return doc.ToolInput.Command
	}
	return doc.Command
}

// greeting tells a session outside the task worktrees what waits while no serve
// runs.
func (c *call) greeting(r *dispatch.Repo) (string, error) {
	b, err := r.Board(c.ctx)
	if err != nil || b.Serving || !b.Busy() {
		return "", err
	}
	return taskstatus.Overview(b.Input), nil
}

func (c *call) failHook(err error) int {
	fmt.Fprintf(c.stderr, "spindle: %v\n", err)
	return failed
}
