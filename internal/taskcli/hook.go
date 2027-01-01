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
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/nudge"
	"github.com/stanlrt/spindle/internal/plugin"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/taskstatus"
	"github.com/stanlrt/spindle/internal/workspace"
	"github.com/stanlrt/spindle/skills"
)

const (
	hookPostToolUse      = "post-tool-use"
	hookUserPromptSubmit = "user-prompt-submit"
	nudgeTokensEnv       = "SPINDLE_NUDGE_TOKENS"
	allowDirectEditEnv   = "SPINDLE_ALLOW_DIRECT_EDIT"
)

// hook runs in every session of the harness, whatever its folder. For Claude
// Code (the default format), exit code 2 is a refusal, exit code 3 tells
// hooks/run-hook to suppress using-spindle inside a task worktree, and
// post-tool-use / user-prompt-submit are strictly advisory (exit 0). For
// --format agy (also auto-detected on camelCase conversationId/hookEventName
// payloads) and --format codex, hook always exits 0 and emits the harness's
// expected JSON/stdout protocol.
func (c *call) hook() int {
	format := "auto"
	args := c.args
	for len(args) > 0 {
		if args[0] == "-h" || args[0] == "--help" {
			c.say("usage: %s", hookUsage)
			return ok
		}
		if args[0] == "--format" {
			if len(args) < 2 {
				fmt.Fprintf(c.stderr, "spindle: --format needs a value\nusage: %s\n", hookUsage)
				return failed
			}
			format = args[1]
			args = args[2:]
			continue
		}
		if v, has := strings.CutPrefix(args[0], "--format="); has {
			format = v
			args = args[1:]
			continue
		}
		break
	}
	switch format {
	case "auto", "claude", "agy", "codex":
	default:
		fmt.Fprintf(c.stderr, "spindle: hook format %q is not known\nusage: %s\n", format, hookUsage)
		return failed
	}
	if len(args) != 1 || (args[0] != session.HookStart &&
		args[0] != session.HookStop &&
		args[0] != session.HookPreToolUse &&
		args[0] != hookPostToolUse &&
		args[0] != hookUserPromptSubmit) {
		fmt.Fprintf(c.stderr, "spindle: hook %s is not known\nusage: %s\n", strings.Join(c.args, " "), hookUsage)
		return failed
	}
	event := args[0]
	in := c.stdin
	if in == nil {
		in = os.Stdin
	}
	payload, err := io.ReadAll(in)
	if err != nil {
		switch format {
		case "agy":
			if event == session.HookPreToolUse {
				fmt.Fprintln(c.stdout, `{"decision":"allow"}`)
			} else {
				fmt.Fprintln(c.stdout, `{}`)
			}
			return ok
		case "codex":
			return ok
		}
		if event == hookPostToolUse || event == hookUserPromptSubmit {
			return ok
		}
		return c.failHook(err)
	}
	switch resolveHookFormat(format, payload) {
	case "agy":
		return c.hookAgy(event, payload)
	case "codex":
		return c.hookCodex(event, payload)
	}
	switch event {
	case hookUserPromptSubmit:
		c.hookUserPromptSubmit(payload)
		return ok
	case hookPostToolUse:
		c.hookPostToolUse("claude", payload)
		return ok
	}
	r, err := c.openForHook(payload)
	if errors.As(err, new(*exec.ExitError)) {
		return ok // git says that this is no repository
	}
	if err != nil {
		return c.failHook(err)
	}
	switch event {
	case session.HookStart:
		text, err := r.SessionStart(c.ctx, payload)
		if errors.Is(err, dispatch.ErrNoTask) {
			if hasSpindleConfig(r) {
				c.recordHookSession("claude", session.HookStart, r.MainRoot(), payload)
			}
			legacyNote := c.maybeDisableLegacyPlugins(r, false)
			includeSkill := os.Getenv("CLAUDE_PLUGIN_ROOT") == ""
			includePlugins := !hasHookAgentID(payload)
			text, err = c.outsideTaskSessionStart(r, includeSkill, includePlugins)
			if err != nil {
				return c.failHook(err)
			}
			fmt.Fprint(c.stdout, appendHookNote(text, legacyNote))
			return ok
		}
		if err != nil {
			return c.failHook(err)
		}
		if hasSpindleConfig(r) {
			c.recordHookSession("claude", session.HookStart, r.MainRoot(), payload)
		}
		legacyNote := c.maybeDisableLegacyPlugins(r, true)
		fmt.Fprint(c.stdout, appendHookNote(text, legacyNote))
		return inTask
	case session.HookPreToolUse:
		cmd := extractHookCommand(payload)
		refusal, err := r.PreToolUse(c.ctx, os.Getenv, cmd, payload)
		switch {
		case errors.Is(err, dispatch.ErrNoTask):
			refusal = c.checkProductEditGuard(r, payload)
		case err != nil:
			return c.failHook(err)
		case refusal == "":
			refusal = c.checkProductEditGuard(r, payload)
		}
		if hasSpindleConfig(r) {
			c.recordHookSession("claude", session.HookPreToolUse, r.MainRoot(), payload)
		}
		if refusal != "" {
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

func resolveHookFormat(explicit string, payload []byte) string {
	if explicit != "" && explicit != "auto" {
		return explicit
	}
	if looksLikeAgyHookPayload(payload) {
		return "agy"
	}
	return "claude"
}

func looksLikeAgyHookPayload(payload []byte) bool {
	var probe struct {
		ConversationID string `json:"conversationId"`
		HookEventName  string `json:"hookEventName"`
	}
	return json.Unmarshal(payload, &probe) == nil && (probe.ConversationID != "" || probe.HookEventName != "")
}

type agyInjectOutput struct {
	InjectSteps []agyInjectStep `json:"injectSteps"`
}

type agyInjectStep struct {
	SystemMessage agySystemMessage `json:"systemMessage"`
}

type agySystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

type agyPostToolUseOutput struct {
	OverwriteResult string `json:"overwriteResult"`
}

type hookDecisionOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

func isAgySubagent(convID, rootConvID string) bool {
	conv := strings.TrimSpace(convID)
	root := strings.TrimSpace(rootConvID)
	return root != "" && root != conv
}

// openForHook opens the repository named by stdin payload's "cwd" field when
// present and pointing to an existing directory, falling back to ".".
func (c *call) openForHook(payload []byte) (*dispatch.Repo, error) {
	return c.openAt(extractHookCwd(payload))
}

func extractHookCwd(payload []byte) string {
	var doc struct {
		Cwd string `json:"cwd"`
	}
	if len(bytes.TrimSpace(payload)) == 0 || json.Unmarshal(payload, &doc) != nil {
		return "."
	}
	candidate := strings.TrimSpace(doc.Cwd)
	if candidate == "" {
		return "."
	}
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		return candidate
	}
	return "."
}

func (c *call) writeJSON(v any) {
	if data, err := json.Marshal(v); err == nil {
		_, _ = c.stdout.Write(append(data, '\n'))
	}
}

// hookAgy handles Antigravity CLI hooks using strict protojson stdout and
// always exiting 0 so normal agy sessions are never disrupted.
func (c *call) hookAgy(event string, payload []byte) int {
	switch event {
	case hookUserPromptSubmit:
		c.hookAgyUserPromptSubmit(payload)
		return ok
	case hookPostToolUse:
		c.hookAgyPostToolUse(payload)
		return ok
	case session.HookStart:
		var meta struct {
			HookEventName      string `json:"hookEventName"`
			InvocationNum      int    `json:"invocationNum"`
			ConversationID     string `json:"conversationId"`
			RootConversationID string `json:"rootConversationId"`
			Cwd                string `json:"cwd"`
			AgentID            string `json:"agentId"`
		}
		_ = json.Unmarshal(payload, &meta)
		if meta.HookEventName == "PreInvocation" && meta.InvocationNum > 0 {
			fmt.Fprintln(c.stdout, `{}`)
			return ok
		}
		r, err := c.openForHook(payload)
		if err != nil {
			if !errors.As(err, new(*exec.ExitError)) {
				fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			}
			fmt.Fprintln(c.stdout, `{}`)
			return ok
		}
		text, err := r.SessionStart(c.ctx, payload)
		if err == nil || errors.Is(err, dispatch.ErrNoTask) {
			if hasSpindleConfig(r) {
				c.recordHookSession("agy", session.HookStart, r.MainRoot(), payload)
			}
		}
		if errors.Is(err, dispatch.ErrNoTask) {
			// On agy, PreInvocation (invocationNum == 0) fires on every new
			// user prompt/wakeup (including right after SessionStart on Turn 1).
			// Outside a task worktree, reset the per-message nudge counter and
			// do not re-inject using-spindle/greeting (which belong on SessionStart).
			if meta.HookEventName == "PreInvocation" {
				if strings.TrimSpace(meta.AgentID) == "" && !isAgySubagent(meta.ConversationID, meta.RootConversationID) {
					if sid := strings.TrimSpace(meta.ConversationID); sid != "" {
						if tracker, _, _, ok := c.openNudgeTracker(meta.Cwd); ok {
							_ = tracker.OnUserMessage(sid)
						}
					}
				}
				fmt.Fprintln(c.stdout, `{}`)
				return ok
			}
			if strings.TrimSpace(meta.AgentID) != "" || isAgySubagent(meta.ConversationID, meta.RootConversationID) {
				fmt.Fprintln(c.stdout, `{}`)
				return ok
			}
			text, err = c.outsideTaskSessionStart(r, true, true)
		}
		if err != nil {
			fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			fmt.Fprintln(c.stdout, `{}`)
			return ok
		}
		if meta.HookEventName != "PreInvocation" && strings.TrimSpace(meta.AgentID) == "" && !isAgySubagent(meta.ConversationID, meta.RootConversationID) {
			text = appendHookNote(text, c.maybeDisableAgyLegacyPlugins(r))
		}
		if text == "" {
			fmt.Fprintln(c.stdout, `{}`)
			return ok
		}
		c.writeJSON(agyInjectOutput{
			InjectSteps: []agyInjectStep{
				{SystemMessage: agySystemMessage{SystemMessage: text}},
			},
		})
		return ok
	case session.HookPreToolUse:
		r, err := c.openForHook(payload)
		if err != nil {
			if !errors.As(err, new(*exec.ExitError)) {
				fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			}
			fmt.Fprintln(c.stdout, `{"decision":"allow"}`)
			return ok
		}
		cmd := extractHookCommand(payload)
		refusal, err := r.PreToolUse(c.ctx, os.Getenv, cmd, payload)
		switch {
		case errors.Is(err, dispatch.ErrNoTask):
			refusal = c.checkProductEditGuard(r, payload)
		case err != nil:
			fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			fmt.Fprintln(c.stdout, `{"decision":"allow"}`)
			return ok
		case refusal == "":
			refusal = c.checkProductEditGuard(r, payload)
		}
		if hasSpindleConfig(r) {
			c.recordHookSession("agy", session.HookPreToolUse, r.MainRoot(), payload)
		}
		if refusal != "" {
			c.writeJSON(hookDecisionOutput{Decision: "deny", Reason: refusal})
			return ok
		}
		if r.InTask() && agyNeedsWaitCap(payload) {
			fmt.Fprintln(c.stdout, `{"decision":"allow","overwrite":{"WaitMsBeforeAsync":5000}}`)
			return ok
		}
		fmt.Fprintln(c.stdout, `{"decision":"allow"}`)
		return ok
	case session.HookStop:
		r, err := c.openForHook(payload)
		if err != nil {
			if !errors.As(err, new(*exec.ExitError)) {
				fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			}
			fmt.Fprintln(c.stdout, `{}`)
			return ok
		}
		refusal, err := r.Stop(c.ctx, payload)
		switch {
		case errors.Is(err, dispatch.ErrNoTask):
			fmt.Fprintln(c.stdout, `{}`)
			return ok
		case err != nil:
			fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			fmt.Fprintln(c.stdout, `{}`)
			return ok
		case refusal != "":
			c.writeJSON(hookDecisionOutput{Decision: "continue", Reason: refusal})
			return ok
		}
		fmt.Fprintln(c.stdout, `{}`)
		return ok
	}
	fmt.Fprintln(c.stdout, `{}`)
	return ok
}

// agyNeedsWaitCap enforces the 5-second non-blocking rule for agy run_command
// calls inside task worktrees when WaitMsBeforeAsync is missing, non-numeric,
// <= 0, or > 5000 (handling both JSON numbers and numeric strings).
func agyNeedsWaitCap(payload []byte) bool {
	var doc struct {
		ToolCall struct {
			Name string `json:"name"`
			Args struct {
				WaitMsBeforeAsync json.RawMessage `json:"WaitMsBeforeAsync"`
			} `json:"args"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return false
	}
	if doc.ToolCall.Name != "run_command" {
		return false
	}
	raw := bytes.TrimSpace(doc.ToolCall.Args.WaitMsBeforeAsync)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return true
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return true
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return true
		}
		v = parsed
	}
	return v <= 0 || v > 5000
}

// hookCodex handles Codex CLI hooks, always exiting 0 and emitting plain stdout
// for SessionStart context and {"decision":"block","reason":...} for Stop and
// PreToolUse refusals.
func (c *call) hookCodex(event string, payload []byte) int {
	switch event {
	case hookUserPromptSubmit:
		c.hookUserPromptSubmit(payload)
		return ok
	case hookPostToolUse:
		c.hookPostToolUse("codex", payload)
		return ok
	}
	r, err := c.openForHook(payload)
	if err != nil {
		if !errors.As(err, new(*exec.ExitError)) {
			fmt.Fprintf(c.stderr, "spindle: %v\n", err)
		}
		return ok
	}
	switch event {
	case session.HookStart:
		text, err := r.SessionStart(c.ctx, payload)
		if errors.Is(err, dispatch.ErrNoTask) {
			text, err = c.outsideTaskSessionStart(r, true, !hasHookAgentID(payload))
		}
		if err != nil {
			fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			return ok
		}
		if hasSpindleConfig(r) {
			c.recordHookSession("codex", session.HookStart, r.MainRoot(), payload)
		}
		fmt.Fprint(c.stdout, text)
		return ok
	case session.HookPreToolUse:
		cmd := extractHookCommand(payload)
		refusal, err := r.PreToolUse(c.ctx, os.Getenv, cmd, payload)
		switch {
		case errors.Is(err, dispatch.ErrNoTask):
			refusal = c.checkProductEditGuard(r, payload)
		case err != nil:
			fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			return ok
		case refusal == "":
			refusal = c.checkProductEditGuard(r, payload)
		}
		if hasSpindleConfig(r) {
			c.recordHookSession("codex", session.HookPreToolUse, r.MainRoot(), payload)
		}
		if refusal != "" {
			c.writeJSON(hookDecisionOutput{Decision: "block", Reason: refusal})
		}
		return ok
	case session.HookStop:
		refusal, err := r.Stop(c.ctx, payload)
		if err != nil {
			if !errors.Is(err, dispatch.ErrNoTask) {
				fmt.Fprintf(c.stderr, "spindle: %v\n", err)
			}
			return ok
		}
		if refusal != "" {
			c.writeJSON(hookDecisionOutput{Decision: "block", Reason: refusal})
		}
		return ok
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
func (c *call) hookPostToolUse(agent string, payload []byte) {
	var doc nudgeHookPayload
	if len(bytes.TrimSpace(payload)) == 0 || json.Unmarshal(payload, &doc) != nil {
		c.recordHookSessionFromPayload(agent, hookPostToolUse, payload)
		return
	}
	repo, workDir, hasRepo := openHookWorkDirAndRepo(doc.Cwd)
	if hasRepo {
		c.recordHookSessionForRepo(agent, hookPostToolUse, repo, payload)
	}
	if strings.TrimSpace(doc.AgentID) != "" {
		return
	}
	sessionID := hookSessionID(doc.SessionID)
	if sessionID == "" {
		return
	}
	obs, ok := observationFromPayload(doc)
	if !ok || !hasRepo {
		return
	}
	tracker, repoRoot, ok := c.openNudgeTrackerWithRepo(repo)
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

func openHookWorkDirAndRepo(cwd string) (*gitx.Repo, string, bool) {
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
		return nil, workDir, false
	}
	return repo, workDir, true
}

func (c *call) openNudgeTracker(cwd string) (*nudge.Tracker, string, string, bool) {
	// Fast-path suppression via SPINDLE_ROLE without spawning any git subprocess.
	if envRole, ok := roleFromEnv(); ok && !envRole.AllowsNudge() {
		return nil, "", "", false
	}
	repo, workDir, ok := openHookWorkDirAndRepo(cwd)
	if !ok {
		return nil, "", "", false
	}
	tracker, repoRoot, ok := c.openNudgeTrackerWithRepo(repo)
	if !ok {
		return nil, "", "", false
	}
	return tracker, repoRoot, workDir, true
}

func (c *call) openNudgeTrackerWithRepo(repo *gitx.Repo) (*nudge.Tracker, string, bool) {
	// Fast-path suppression via SPINDLE_ROLE without spawning any git subprocess.
	if envRole, ok := roleFromEnv(); ok && !envRole.AllowsNudge() {
		return nil, "", false
	}
	if repo == nil {
		return nil, "", false
	}
	role := detectSessionRole(c.ctx, repo)
	if !role.AllowsNudge() {
		return nil, "", false
	}
	tokens := resolveNudgeTokens(c.ctx, repo.Root)
	if tokens <= 0 {
		return nil, "", false
	}
	commonDir, err := repo.Git(c.ctx, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || commonDir == "" {
		return nil, "", false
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
		return nil, "", false
	}
	return tracker, repo.Root, true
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
// .spindle.toml ([profiles.<active>].nudge_tokens, or 0 when the active
// profile uses executor = "small"), then nudge.DefaultNudgeTokens.
func resolveNudgeTokens(ctx context.Context, repoRoot string) int {
	if raw := strings.TrimSpace(os.Getenv(nudgeTokensEnv)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			if n <= 0 {
				return 0
			}
			return n
		}
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, dispatch.ControlFile))
	if err == nil && len(data) > 0 {
		if ctrl, perr := dispatch.ParseControl(data); perr == nil {
			prof := ctrl.Profile
			localRoot := dispatch.MainCheckoutRoot(ctx, repoRoot)
			if resolved, _, rerr := dispatch.ResolveProfile(ctrl, localRoot, dispatch.MachineEnv{}); rerr == nil && resolved != "" {
				prof = resolved
			}
			if p, ok := ctrl.Profiles[prof]; ok {
				return p.NudgeTokens
			}
		}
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

// extractHookCommand pulls tool_input.command (Claude/Codex),
// toolCall.args.CommandLine (Agy), or top-level command from a PreToolUse JSON
// payload when present.
func extractHookCommand(payload []byte) string {
	var doc struct {
		Command   string `json:"command"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
		ToolCall struct {
			Args struct {
				CommandLine string `json:"CommandLine"`
			} `json:"args"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return ""
	}
	if doc.ToolInput.Command != "" {
		return doc.ToolInput.Command
	}
	if doc.ToolCall.Args.CommandLine != "" {
		return doc.ToolCall.Args.CommandLine
	}
	return doc.Command
}

const maxDisplayPluginMatches = 16

func hasHookAgentID(payload []byte) bool {
	var doc struct {
		AgentID      string `json:"agent_id"`
		AgentIDCamel string `json:"agentId"`
	}
	if len(bytes.TrimSpace(payload)) == 0 || json.Unmarshal(payload, &doc) != nil {
		return false
	}
	return strings.TrimSpace(doc.AgentID) != "" || strings.TrimSpace(doc.AgentIDCamel) != ""
}

func formatActivePlugins(plugins []dispatch.ActivePlugin) string {
	if len(plugins) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Active repository plugins\n\n")
	b.WriteString("When your task matches a plugin's scope, read its declared brainstorming/planning skill files before finalizing a design or plan:\n")
	for _, p := range plugins {
		fmt.Fprintf(&b, "- `%s`: %s", p.Name, strings.TrimSpace(p.Description))
		if len(p.Matches) > 0 {
			shown := p.Matches
			extra := 0
			if len(shown) > maxDisplayPluginMatches {
				extra = len(shown) - maxDisplayPluginMatches
				shown = shown[:maxDisplayPluginMatches]
			}
			quoted := make([]string, len(shown))
			for i, m := range shown {
				quoted[i] = "`" + m + "`"
			}
			b.WriteString(" (matches: " + strings.Join(quoted, ", "))
			if extra > 0 {
				fmt.Fprintf(&b, ", +%d more", extra)
			}
			b.WriteString(")")
		}
		b.WriteByte('\n')
		for _, sk := range p.Skills {
			stages := make([]string, len(sk.When))
			for i, st := range sk.When {
				stages[i] = string(st)
			}
			fmt.Fprintf(&b, "  - `%s` [%s]: `%s` — %s\n", sk.Name, strings.Join(stages, ", "), sk.Path, strings.TrimSpace(sk.Description))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// outsideTaskSessionStart builds the SessionStart context for a session running
// outside a task worktree. When includeSkill is true and the repository uses
// Spindle (either via .spindle.toml or an active board greeting),
// it prepends the embedded using-spindle skill. When includePlugins is true and
// .spindle.toml configures active repository plugins with brainstorming or
// planning skills, it appends a concise summary of those plugins and skills.
func (c *call) outsideTaskSessionStart(r *dispatch.Repo, includeSkill, includePlugins bool) (string, error) {
	greeting, err := c.greeting(r)
	if err != nil {
		return "", err
	}
	var pluginSummary string
	if includePlugins && hasSpindleConfig(r) {
		pluginSummary = formatActivePlugins(r.ActivePluginsForStages(plugin.StageBrainstorming, plugin.StagePlanning))
	}
	var parts []string
	if includeSkill && (greeting != "" || r.HasControl() || pluginSummary != "") {
		if skill := skills.UsingSpindle(); skill != "" {
			parts = append(parts, skill)
		}
	}
	if pluginSummary != "" {
		parts = append(parts, pluginSummary)
	}
	if greeting != "" {
		parts = append(parts, greeting)
	}
	if len(parts) == 0 {
		return "", nil
	}
	out := strings.Join(parts, "\n\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out, nil
}

// hasSpindleConfig reports whether r's checkout or main checkout has .spindle.toml.
func hasSpindleConfig(r *dispatch.Repo) bool {
	if r == nil {
		return false
	}
	if r.HasControl() {
		return true
	}
	if mainRoot := r.MainRoot(); mainRoot != "" {
		_, err := os.Stat(filepath.Join(mainRoot, dispatch.ControlFile))
		return err == nil
	}
	return false
}

// maybeDisableLegacyPlugins best-effort disables conflicting legacy plugins in
// <targetRoot>/.claude/settings.local.json when running inside a Spindle-
// configured repository. Inside a Spindle task worktree (inTaskWorktree == true)
// it targets MainRoot so task worktrees stay clean; outside a task worktree it
// targets the active checkout Root (e.g. a user's linked worktree) so Claude
// Code and spindle doctor in that checkout observe the override. It never fails
// the hook on I/O errors.
func (c *call) maybeDisableLegacyPlugins(r *dispatch.Repo, inTaskWorktree bool) string {
	if c.disableLegacyPlugins == nil || !hasSpindleConfig(r) {
		return ""
	}
	targetRoot := r.MainRoot()
	if !inTaskWorktree {
		if root := r.Root(); root != "" {
			targetRoot = root
		}
	}
	if targetRoot == "" {
		return ""
	}
	disabled, err := c.disableLegacyPlugins(targetRoot)
	if err != nil || len(disabled) == 0 {
		return ""
	}
	return fmt.Sprintf("spindle: disabled conflicting legacy plugin(s) (%s) in .claude/settings.local.json (effective on next Claude Code session start if already loaded).\n",
		strings.Join(disabled, ", "))
}

// maybeDisableAgyLegacyPlugins best-effort disables conflicting legacy agy
// plugins when running inside a Spindle-configured repository. It never fails
// the hook on errors.
func (c *call) maybeDisableAgyLegacyPlugins(r *dispatch.Repo) string {
	if c.disableAgyLegacyPlugins == nil || !hasSpindleConfig(r) {
		return ""
	}
	disabled, err := c.disableAgyLegacyPlugins()
	if err != nil || len(disabled) == 0 {
		return ""
	}
	return fmt.Sprintf("spindle: disabled conflicting legacy agy plugin(s) (%s) (effective on next session start if already loaded).\n",
		strings.Join(disabled, ", "))
}

func appendHookNote(text, note string) string {
	if note == "" {
		return text
	}
	if text == "" {
		return note
	}
	if !strings.HasSuffix(text, "\n") {
		return text + "\n" + note
	}
	return text + note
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

type agyNudgePayload struct {
	HookEventName      string `json:"hookEventName"`
	InvocationNum      int    `json:"invocationNum"`
	ConversationID     string `json:"conversationId"`
	RootConversationID string `json:"rootConversationId"`
	Cwd                string `json:"cwd"`
	AgentID            string `json:"agentId"`
	ToolCall           struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"toolCall"`
	Result       json.RawMessage `json:"result"`
	ToolResponse json.RawMessage `json:"toolResponse"`
	ToolResult   json.RawMessage `json:"toolResult"`
	Bytes        int             `json:"bytes"`
}

func decodeJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false
	}
	return s, true
}

func (c *call) hookAgyUserPromptSubmit(payload []byte) {
	var doc agyNudgePayload
	if len(bytes.TrimSpace(payload)) == 0 || json.Unmarshal(payload, &doc) != nil {
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	if doc.InvocationNum > 0 || strings.TrimSpace(doc.AgentID) != "" || isAgySubagent(doc.ConversationID, doc.RootConversationID) {
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	if sessionID := strings.TrimSpace(doc.ConversationID); sessionID != "" {
		if tracker, _, _, ok := c.openNudgeTracker(doc.Cwd); ok {
			_ = tracker.OnUserMessage(sessionID)
		}
	}
	fmt.Fprintln(c.stdout, `{}`)
}

func (c *call) hookAgyPostToolUse(payload []byte) {
	var doc agyNudgePayload
	if len(bytes.TrimSpace(payload)) == 0 || json.Unmarshal(payload, &doc) != nil {
		c.recordHookSessionFromPayload("agy", hookPostToolUse, payload)
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	repo, workDir, hasRepo := openHookWorkDirAndRepo(doc.Cwd)
	if hasRepo {
		c.recordHookSessionForRepo("agy", hookPostToolUse, repo, payload)
	}
	if strings.TrimSpace(doc.AgentID) != "" || isAgySubagent(doc.ConversationID, doc.RootConversationID) {
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	sessionID := strings.TrimSpace(doc.ConversationID)
	if sessionID == "" {
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	obs, ok := agyObservationFromPayload(doc)
	if !ok || !hasRepo {
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	tracker, repoRoot, ok := c.openNudgeTrackerWithRepo(repo)
	if !ok {
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	if obs.Path != "" {
		if !filepath.IsAbs(obs.Path) {
			obs.Path = filepath.Join(workDir, obs.Path)
		}
		obs.Path = resolvePathForRepo(repoRoot, obs.Path)
	} else {
		switch strings.ToLower(strings.TrimSpace(doc.ToolCall.Name)) {
		case "grep_search", "find_by_name", "list_dir", "glob", "grep":
			obs.Path = resolvePathForRepo(repoRoot, workDir)
		}
	}
	decision, err := tracker.OnObservation(sessionID, obs)
	if err != nil || !decision.Steer || decision.Message == "" {
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	// PostToolUse on agy accepts only {} or {"overwriteResult": "<string>"} under
	// strict protojson. Only emit overwriteResult when stdin explicitly carried a
	// "result" string so tool output is never clobbered.
	resultStr, hasResult := decodeJSONString(doc.Result)
	if !hasResult {
		fmt.Fprintln(c.stdout, `{}`)
		return
	}
	c.writeJSON(agyPostToolUseOutput{
		OverwriteResult: resultStr + "\n\n" + decision.Message,
	})
}

func agyObservationFromPayload(doc agyNudgePayload) (nudge.Observation, bool) {
	var args struct {
		Path          string `json:"Path"`
		PathLower     string `json:"path"`
		FilePath      string `json:"file_path"`
		TargetFile    string `json:"TargetFile"`
		SearchPath    string `json:"SearchPath"`
		DirectoryPath string `json:"DirectoryPath"`
		CommandLine   string `json:"CommandLine"`
		Command       string `json:"command"`
	}
	if len(doc.ToolCall.Args) > 0 {
		_ = json.Unmarshal(doc.ToolCall.Args, &args)
	}
	filePath := firstNonEmpty(args.Path, args.PathLower, args.FilePath, args.TargetFile, args.SearchPath, args.DirectoryPath)
	command := firstNonEmpty(args.CommandLine, args.Command)
	respRaw := firstNonEmptyJSON(doc.Result, doc.ToolResponse, doc.ToolResult)
	switch strings.ToLower(strings.TrimSpace(doc.ToolCall.Name)) {
	case "read_file", "view_file", "view_file_outline", "view_code_item", "grep_search", "find_by_name", "list_dir", "read", "glob", "grep":
		return nudge.Observation{
			Kind:    nudge.ObsRead,
			Path:    filePath,
			Content: extractResponseText(respRaw),
			Bytes:   doc.Bytes,
		}, true
	case "run_command", "bash":
		return nudge.Observation{
			Kind:    nudge.ObsCommand,
			Command: command,
			Content: extractResponseText(respRaw),
			Bytes:   doc.Bytes,
		}, true
	case "search_web", "read_url_content", "webfetch", "websearch":
		return nudge.Observation{
			Kind:    nudge.ObsWeb,
			Content: extractResponseText(respRaw),
			Bytes:   doc.Bytes,
		}, true
	case "edit_file", "write_file", "replace_file_content", "multi_replace_file_content", "edit", "write":
		return nudge.Observation{
			Kind: nudge.ObsEdit,
			Path: filePath,
		}, true
	case "invoke_subagent", "agent", "task":
		return nudge.Observation{
			Kind: nudge.ObsDelegate,
		}, true
	default:
		return nudge.Observation{}, false
	}
}

func firstNonEmptyJSON(values ...json.RawMessage) json.RawMessage {
	for _, raw := range values {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			return trimmed
		}
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// checkProductEditGuard refuses direct edits/writes to product code inside a
// Spindle-managed repository (.spindle.toml present) when the session is
// neither a Spindle task worker (builder/reviewer worktree or SPINDLE_ROLE)
// nor operating inside an active Spindle run.
func (c *call) checkProductEditGuard(r *dispatch.Repo, payload []byte) string {
	if v := strings.TrimSpace(os.Getenv(allowDirectEditEnv)); v == "1" || strings.EqualFold(v, "true") {
		return ""
	}
	if !hasSpindleConfig(r) {
		return ""
	}
	targets := extractEditTargets(payload)
	if len(targets) == 0 {
		return ""
	}
	if r.InTask() {
		return ""
	}
	repoRoot := r.Root()
	if role := detectSessionRole(c.ctx, &gitx.Repo{Root: repoRoot}); role == nudge.RoleBuilder || role == nudge.RoleReviewer {
		return ""
	}
	workDir := canonicalizePath(extractHookCwd(payload))
	if c.hasActiveSpindleRun(repoRoot, workDir) {
		return ""
	}
	canonicalRoot := canonicalizePath(repoRoot)
	for _, target := range targets {
		p := target
		if !filepath.IsAbs(p) {
			p = filepath.Join(workDir, p)
		}
		p = canonicalizePath(p)
		rel, err := filepath.Rel(canonicalRoot, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		clean := path.Clean(filepath.ToSlash(rel))
		if isPlanningOrControlPath(clean) {
			continue
		}
		return fmt.Sprintf(
			"Refused: %s is product code in a Spindle-managed repository. Do not edit product code directly on a branch. Start work through Spindle: run 'spindle new --quick <type> <slug>' + 'spindle start' for a single-branch change, or create task folders under docs/spindle/tasks/ and run 'spindle serve' for parallel tasks. (Read the using-spindle / brainstorming / writing-plans / writing-tasks skills first.)",
			clean,
		)
	}
	return ""
}

// canonicalizePath resolves symlinks through the deepest existing ancestor of p
// (including dangling symlinks) and reattaches any non-existent trailing path
// components. This defeats both symlinked-checkout + multi-level new-dir
// bypasses and symlinks inside allowed directories pointing to product code.
func canonicalizePath(p string) string {
	if strings.TrimSpace(p) == "" {
		return p
	}
	cur, err := filepath.Abs(p)
	if err != nil {
		cur = filepath.Clean(p)
	}
	const maxSymlinkHops = 40
	for hops := 0; hops < maxSymlinkHops; hops++ {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return real
		}
		// Walk upward until we hit either a symlink (which may be dangling) or
		// an existing ancestor whose symlinks can be resolved.
		var suffix []string
		walk := cur
		followedDangling := false
		for {
			if fi, lerr := os.Lstat(walk); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
				linkTarget, rerr := os.Readlink(walk)
				if rerr != nil {
					break
				}
				resolved := linkTarget
				if !filepath.IsAbs(resolved) {
					resolved = filepath.Join(filepath.Dir(walk), resolved)
				}
				for i := len(suffix) - 1; i >= 0; i-- {
					resolved = filepath.Join(resolved, suffix[i])
				}
				cur = filepath.Clean(resolved)
				followedDangling = true
				break
			}
			parent := filepath.Dir(walk)
			if parent == walk {
				return cur
			}
			suffix = append(suffix, filepath.Base(walk))
			walk = parent
			if real, rerr := filepath.EvalSymlinks(walk); rerr == nil {
				for i := len(suffix) - 1; i >= 0; i-- {
					real = filepath.Join(real, suffix[i])
				}
				return real
			}
		}
		if !followedDangling {
			return cur
		}
	}
	return cur
}

func (c *call) hasActiveSpindleRun(repoRoot, workDir string) bool {
	if c.activeRun != nil && c.activeRun(workDir) {
		return true
	}
	return hasActiveRunFiles(repoRoot)
}

func hasActiveRunFiles(repoRoot string) bool {
	if strings.TrimSpace(repoRoot) == "" {
		return false
	}
	if raw, err := os.ReadFile(workspace.StatusFile(repoRoot)); err == nil {
		var snap struct {
			Active bool `json:"active"`
		}
		if json.Unmarshal(raw, &snap) == nil && snap.Active {
			return true
		}
	}
	if runDir, ok, err := workspace.CurrentRunDir(repoRoot); err == nil && ok {
		if raw, err := os.ReadFile(filepath.Join(runDir, "state.json")); err == nil {
			var st struct {
				Finished *string `json:"finished"`
			}
			if json.Unmarshal(raw, &st) == nil && (st.Finished == nil || strings.TrimSpace(*st.Finished) == "") {
				return true
			}
		}
	}
	return false
}

// isPlanningOrControlPath reports whether a repo-relative slash-separated path
// is a planning, docs, task-spec, gate, or harness/Spindle control file that
// may be edited outside a builder worktree or active Spindle run.
func isPlanningOrControlPath(clean string) bool {
	return isPlanningOrControlPathForOS(clean, runtime.GOOS == "darwin" || runtime.GOOS == "windows")
}

func isPlanningOrControlPathForOS(clean string, caseInsensitive bool) bool {
	if clean == "" || clean == "." {
		return true
	}
	check := clean
	if caseInsensitive {
		check = strings.ToLower(clean)
	}
	if check == ".spindle.toml" ||
		check == ".spindle" || strings.HasPrefix(check, ".spindle/") ||
		check == "docs" || strings.HasPrefix(check, "docs/") ||
		check == ".agents" || strings.HasPrefix(check, ".agents/") ||
		check == ".claude" || strings.HasPrefix(check, ".claude/") ||
		check == ".codex" || strings.HasPrefix(check, ".codex/") {
		return true
	}
	return strings.HasSuffix(strings.ToLower(clean), ".md")
}

func isEditToolName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "edit", "write", "multiedit", "notebookedit",
		"edit_file", "write_file", "replace_file_content", "multi_replace_file_content",
		"write_to_file", "apply_patch":
		return true
	}
	return false
}

func extractEditTargets(payload []byte) []string {
	if len(bytes.TrimSpace(payload)) == 0 {
		return nil
	}
	var doc struct {
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
		ToolCall  struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return nil
	}
	toolName := firstNonEmpty(doc.ToolCall.Name, doc.ToolName)
	if !isEditToolName(toolName) {
		return nil
	}
	rawArgs := firstNonEmptyJSON(doc.ToolCall.Args, doc.ToolInput)
	if len(rawArgs) == 0 {
		return nil
	}
	var args struct {
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		PathCap      string `json:"Path"`
		TargetFile   string `json:"TargetFile"`
		TargetLower  string `json:"target_file"`
		NotebookPath string `json:"notebook_path"`
		NotebookCap  string `json:"NotebookPath"`
		Patch        string `json:"patch"`
		Input        string `json:"input"`
	}
	if err := json.Unmarshal(rawArgs, &args); err == nil {
		if target := firstNonEmpty(args.FilePath, args.Path, args.PathCap, args.TargetFile, args.TargetLower, args.NotebookPath, args.NotebookCap); target != "" {
			return []string{target}
		}
		if strings.EqualFold(strings.TrimSpace(toolName), "apply_patch") {
			if patchText := firstNonEmpty(args.Patch, args.Input); patchText != "" {
				return extractApplyPatchTargets(patchText)
			}
		}
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(toolName), "apply_patch") {
		var patchText string
		if err := json.Unmarshal(rawArgs, &patchText); err == nil && strings.TrimSpace(patchText) != "" {
			return extractApplyPatchTargets(patchText)
		}
	}
	return nil
}

func extractApplyPatchTargets(patchText string) []string {
	var out []string
	for _, rawLine := range strings.Split(strings.ReplaceAll(patchText, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		for _, prefix := range []string{"*** Update File:", "*** Add File:", "*** Delete File:", "*** Move to:"} {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				if p := strings.TrimSpace(rest); p != "" {
					out = append(out, p)
				}
				break
			}
		}
	}
	return out
}

func (c *call) failHook(err error) int {
	fmt.Fprintf(c.stderr, "spindle: %v\n", err)
	return failed
}
