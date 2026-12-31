package taskcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/gitx"
)

const (
	sessionUsage             = "spindle session check [--copy]"
	sessionMarkerRefreshAge  = time.Hour
	sessionMarkerMaxEntries  = 200
	sessionMarkerKeepEntries = 150
	clipboardTimeout         = 500 * time.Millisecond
)

// SessionCheckEnv injects environment, working directory, and clipboard access
// so `spindle session check` tests never touch the live host clipboard or env.
type SessionCheckEnv struct {
	Dir           string
	Getenv        func(string) string
	CopyClipboard func(ctx context.Context, text string) error
}

type sessionMarkerFile struct {
	Agent      string `json:"agent"`
	SessionID  string `json:"session_id"`
	Event      string `json:"event,omitempty"`
	RecordedAt string `json:"recorded_at"`
}

type activeAgentSession struct {
	Agent     string // "claude", "agy", "codex"
	CLI       string // "claude", "agy", "codex"
	SessionID string
}

// SessionCommand returns the `spindle session` command (`spindle session check [--copy]`).
func SessionCommand() cli.Command {
	return cli.Command{
		Name:    "session",
		Summary: "verify that Spindle hooks are active in the current agent session",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			return RunSessionCommand(ctx, args, SessionCheckEnv{}, stdout, stderr)
		},
	}
}

// RunSessionCommand dispatches `spindle session` subcommands.
func RunSessionCommand(ctx context.Context, args []string, env SessionCheckEnv, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "usage: %s\n", sessionUsage)
		return refused
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintf(stdout, "usage: %s\n", sessionUsage)
		return ok
	}
	if args[0] != "check" {
		fmt.Fprintf(stderr, "spindle session: unknown subcommand %q\nusage: %s\n", args[0], sessionUsage)
		return refused
	}
	return RunSessionCheck(ctx, args[1:], env, stdout, stderr)
}

// RunSessionCheck implements `spindle session check [--copy]`.
func RunSessionCheck(ctx context.Context, args []string, env SessionCheckEnv, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("session check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var doCopy bool
	fs.BoolVar(&doCopy, "copy", false, "copy the restart command to the system clipboard when hooks are inactive")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stdout, "usage: %s\n", sessionUsage)
			return ok
		}
		fmt.Fprintf(stderr, "spindle session check: %v\nusage: %s\n", err, sessionUsage)
		return refused
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "spindle session check: unexpected argument %q\nusage: %s\n", fs.Arg(0), sessionUsage)
		return refused
	}

	getenv := env.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if isCIEnv(getenv) {
		return ok
	}
	sessions := detectActiveAgentSessions(getenv)
	if len(sessions) == 0 {
		// Human terminal: no agent session active.
		return ok
	}

	dir := strings.TrimSpace(env.Dir)
	if dir == "" {
		dir = "."
	}
	repo, err := gitx.Open(dir)
	if err != nil {
		// Outside a git repository.
		return ok
	}
	if ctx == nil {
		ctx = context.Background()
	}
	mainRoot := dispatch.MainCheckoutRoot(ctx, repo.Root)
	if strings.TrimSpace(mainRoot) == "" {
		mainRoot = repo.Root
	}
	mainRoot = filepath.FromSlash(mainRoot)
	if !hasSpindleControlAt(repo.Root, mainRoot) {
		// Outside a Spindle-configured repository.
		return ok
	}

	for _, s := range sessions {
		if HasSessionMarker(mainRoot, s.Agent, s.SessionID) {
			return ok
		}
	}

	primary := sessions[0]
	restartCmd := formatRestartCommand(mainRoot, primary.CLI)

	copied := false
	if doCopy {
		copyFn := env.CopyClipboard
		if copyFn == nil {
			copyFn = copyToSystemClipboard
		}
		if err := copyFn(ctx, restartCmd); err == nil {
			copied = true
		}
	}

	if copied {
		fmt.Fprintf(stdout, "%s (copied to clipboard)\n", restartCmd)
	} else {
		fmt.Fprintln(stdout, restartCmd)
	}
	return failed
}

// SessionMarkerPath returns <mainRoot>/.spindle/sessions/<sha256(agent + ":" + sessionID)>.
func SessionMarkerPath(mainRoot, agent, sessionID string) string {
	sum := sha256.Sum256([]byte(agent + ":" + sessionID))
	return filepath.Join(mainRoot, ".spindle", "sessions", fmt.Sprintf("%x", sum))
}

// HasSessionMarker reports whether a recorded Spindle hook marker exists for
// (agent, sessionID) under mainRoot.
func HasSessionMarker(mainRoot, agent, sessionID string) bool {
	if strings.TrimSpace(mainRoot) == "" || strings.TrimSpace(agent) == "" || strings.TrimSpace(sessionID) == "" {
		return false
	}
	_, err := os.Stat(SessionMarkerPath(mainRoot, agent, sessionID))
	return err == nil
}

// RecordSessionMarker records a lock-free session marker under
// <mainRoot>/.spindle/sessions/<sha256(agent + ":" + sessionID)>. If the marker
// already exists and is younger than 1 hour, it performs zero writes. If older
// than 1 hour, it refreshes mtime. After writing a new marker, it prunes the
// sessions directory past 200 entries down to the 150 newest.
func RecordSessionMarker(mainRoot, agent, sessionID, event string, now time.Time) error {
	mainRoot = strings.TrimSpace(mainRoot)
	agent = strings.TrimSpace(agent)
	sessionID = strings.TrimSpace(sessionID)
	if mainRoot == "" || agent == "" || sessionID == "" {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}

	markerPath := SessionMarkerPath(mainRoot, agent, sessionID)
	if fi, err := os.Stat(markerPath); err == nil {
		if now.Sub(fi.ModTime()) < sessionMarkerRefreshAge {
			return nil
		}
		_ = os.Chtimes(markerPath, now, now)
		return nil
	}

	dir := filepath.Dir(markerPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	payload, err := json.Marshal(sessionMarkerFile{
		Agent:      agent,
		SessionID:  sessionID,
		Event:      event,
		RecordedAt: now.UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if err := atomicfile.Write(dir, filepath.Base(markerPath), payload, 0o644); err != nil {
		return err
	}
	_ = os.Chtimes(markerPath, now, now)
	pruneSessionMarkers(dir, sessionMarkerMaxEntries, sessionMarkerKeepEntries)
	return nil
}

func pruneSessionMarkers(dir string, maxEntries, keepEntries int) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= maxEntries {
		return
	}
	type item struct {
		name    string
		modTime time.Time
	}
	items := make([]item, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || strings.Contains(e.Name(), atomicfile.TempMark) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, item{name: e.Name(), modTime: fi.ModTime()})
	}
	if len(items) <= maxEntries {
		return
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].modTime.Equal(items[j].modTime) {
			return items[i].modTime.After(items[j].modTime)
		}
		return items[i].name > items[j].name
	})
	for _, old := range items[keepEntries:] {
		_ = os.Remove(filepath.Join(dir, old.name))
	}
}

// extractHookSessionIDs collects all distinct session IDs for agent from a hook
// stdin JSON payload (session_id, conversationId, rootConversationId, thread_id)
// and environment variables.
func extractHookSessionIDs(agent string, payload []byte, getenv func(string) string) []string {
	if getenv == nil {
		getenv = os.Getenv
	}
	var doc struct {
		SessionID          string `json:"session_id"`
		ConversationID     string `json:"conversationId"`
		RootConversationID string `json:"rootConversationId"`
		ThreadID           string `json:"thread_id"`
	}
	if len(bytes.TrimSpace(payload)) > 0 {
		_ = json.Unmarshal(payload, &doc)
	}
	var ids []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(ids, v) {
			ids = append(ids, v)
		}
	}
	add(doc.SessionID)
	add(doc.ConversationID)
	add(doc.RootConversationID)
	add(doc.ThreadID)

	switch agent {
	case "agy":
		add(getenv("ANTIGRAVITY_CONVERSATION_ID"))
	case "codex":
		add(getenv("CODEX_THREAD_ID"))
	case "claude":
		add(getenv("CLAUDE_SESSION_ID"))
		add(getenv("CLAUDE_CODE_SESSION_ID"))
	}
	return ids
}

func (c *call) recordHookSession(agent, event, mainRoot string, payload []byte) {
	mainRoot = filepath.FromSlash(strings.TrimSpace(mainRoot))
	if mainRoot == "" {
		return
	}
	ids := extractHookSessionIDs(agent, payload, os.Getenv)
	if len(ids) == 0 {
		return
	}
	now := time.Now()
	if c.options.Now != nil {
		now = c.options.Now()
	}
	for _, id := range ids {
		_ = RecordSessionMarker(mainRoot, agent, id, event, now)
	}
}

func (c *call) recordHookSessionForRepo(agent, event string, repo *gitx.Repo, payload []byte) {
	if repo == nil {
		return
	}
	ids := extractHookSessionIDs(agent, payload, os.Getenv)
	if len(ids) == 0 {
		return
	}
	mainRoot := dispatch.MainCheckoutRoot(c.ctx, repo.Root)
	if strings.TrimSpace(mainRoot) == "" {
		mainRoot = repo.Root
	}
	mainRoot = filepath.FromSlash(mainRoot)
	if !hasSpindleControlAt(repo.Root, mainRoot) {
		return
	}
	now := time.Now()
	if c.options.Now != nil {
		now = c.options.Now()
	}
	for _, id := range ids {
		_ = RecordSessionMarker(mainRoot, agent, id, event, now)
	}
}

func (c *call) recordHookSessionFromPayload(agent, event string, payload []byte) {
	ids := extractHookSessionIDs(agent, payload, os.Getenv)
	if len(ids) == 0 {
		return
	}
	dir := extractHookCwd(payload)
	repo, err := gitx.Open(dir)
	if err != nil {
		return
	}
	c.recordHookSessionForRepo(agent, event, repo, payload)
}

func hasSpindleControlAt(repoRoot, mainRoot string) bool {
	if repoRoot != "" {
		if _, err := os.Stat(filepath.Join(repoRoot, dispatch.ControlFile)); err == nil {
			return true
		}
	}
	if mainRoot != "" && mainRoot != repoRoot {
		if _, err := os.Stat(filepath.Join(mainRoot, dispatch.ControlFile)); err == nil {
			return true
		}
	}
	return false
}

func isCIEnv(getenv func(string) string) bool {
	for _, key := range []string{"CI", "GITHUB_ACTIONS"} {
		switch strings.ToLower(strings.TrimSpace(getenv(key))) {
		case "true", "1":
			return true
		}
	}
	return false
}

func detectActiveAgentSessions(getenv func(string) string) []activeAgentSession {
	var out []activeAgentSession
	add := func(agent, cliName, val string) {
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		for _, existing := range out {
			if existing.Agent == agent && existing.SessionID == val {
				return
			}
		}
		out = append(out, activeAgentSession{Agent: agent, CLI: cliName, SessionID: val})
	}
	add("agy", "agy", getenv("ANTIGRAVITY_CONVERSATION_ID"))
	add("codex", "codex", getenv("CODEX_THREAD_ID"))
	add("claude", "claude", getenv("CLAUDE_SESSION_ID"))
	add("claude", "claude", getenv("CLAUDE_CODE_SESSION_ID"))
	return out
}

func formatRestartCommand(mainRoot, cliName string) string {
	escaped := strings.ReplaceAll(mainRoot, "'", `'\''`)
	return fmt.Sprintf("cd '%s' && git pull --ff-only origin main && %s", escaped, cliName)
}

func copyToSystemClipboard(ctx context.Context, text string) error {
	candidates := [][]string{
		{"pbcopy"},
		{"wl-copy"},
		{"xclip", "-selection", "clipboard"},
		{"xsel", "--clipboard", "--input"},
		{"clip"},
	}
	var lastErr error
	for _, argv := range candidates {
		if runtime.GOOS == "linux" {
			if argv[0] == "wl-copy" && strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
				continue
			}
			if (argv[0] == "xclip" || argv[0] == "xsel") && strings.TrimSpace(os.Getenv("DISPLAY")) == "" {
				continue
			}
		}
		bin, err := exec.LookPath(argv[0])
		if err != nil {
			lastErr = err
			continue
		}
		runCtx, cancel := context.WithTimeout(ctx, clipboardTimeout)
		cmd := exec.CommandContext(runCtx, bin, argv[1:]...)
		cmd.WaitDelay = 200 * time.Millisecond
		cmd.Stdin = strings.NewReader(text)
		err = cmd.Run()
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
	}
	if lastErr == nil {
		return errors.New("no clipboard tool available")
	}
	return lastErr
}
