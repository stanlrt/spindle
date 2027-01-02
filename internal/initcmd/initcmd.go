// Package initcmd implements `spindle init`: repository onboarding that creates
// .spindle.toml, merges Spindle hooks into harness config files without
// clobbering existing user hooks, updates .gitignore, and optionally runs
// user-level harness setup.
package initcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
)

// Options controls `spindle init` flags.
type Options struct {
	DryRun         bool
	NoUser         bool
	Yes            bool
	ShareTelemetry bool
}

// UserSetupFunc runs user-level harness setup (Claude/agy/Codex status lines
// and legacy plugin disabling). Supplied by cmd/spindle so internal/initcmd
// stays free of harness/config dependencies.
type UserSetupFunc func(ctx context.Context, repoRoot string, dryRun, yes bool, stdout, stderr io.Writer) error

// Env supplies outside-world dependencies for Run.
type Env struct {
	Dir       string // working directory (default ".")
	Out       io.Writer
	ErrOut    io.Writer
	UserSetup UserSetupFunc
}

// StackInfo summarizes detected lockfiles and suggested test gate command.
type StackInfo struct {
	Lockfiles []string
	FullGate  string
}

// Result records what Run planned or applied.
type Result struct {
	RepoRoot string
	Stack    StackInfo
	Actions  []string
}

var knownLockfiles = []string{
	"go.sum",
	"bun.lock",
	"pnpm-lock.yaml",
	"package-lock.json",
	"yarn.lock",
	"Cargo.lock",
	"uv.lock",
	"poetry.lock",
}

var defaultDisabledLegacyPlugins = []string{
	"superpowers@claude-plugins-official",
	"superpowers@superpowers-marketplace",
	"superpowers-custom@superpowers-custom",
}

// InitCommand returns the `spindle init` CLI command.
func InitCommand(userSetup UserSetupFunc) cli.Command {
	return cli.Command{
		Name:    "init",
		Summary: "initialize Spindle configuration and harness hooks in this repository",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			fs := flag.NewFlagSet("init", flag.ContinueOnError)
			fs.SetOutput(stderr)
			var o Options
			fs.BoolVar(&o.DryRun, "dry-run", false, "print planned changes without modifying files")
			fs.BoolVar(&o.NoUser, "no-user", false, "skip user-level harness statusline and plugin setup")
			fs.BoolVar(&o.Yes, "yes", false, "apply user-level setup changes without prompting")
			fs.BoolVar(&o.ShareTelemetry, "share-telemetry", false, "opt in to sharing anonymized aggregate telemetry ([telemetry] share = true)")
			if err := fs.Parse(args); err != nil {
				return 2
			}
			if fs.NArg() != 0 {
				fmt.Fprintf(stderr, "spindle init: unexpected argument %q\n", fs.Arg(0))
				return 2
			}
			if _, err := Run(ctx, Env{Dir: ".", Out: stdout, ErrOut: stderr, UserSetup: userSetup}, o); err != nil {
				fmt.Fprintln(stderr, "spindle init:", err)
				return 1
			}
			return 0
		},
	}
}

// Run executes repository onboarding according to env and opts.
func Run(ctx context.Context, env Env, opts Options) (*Result, error) {
	out := env.Out
	if out == nil {
		out = io.Discard
	}
	errOut := env.ErrOut
	if errOut == nil {
		errOut = out
	}
	dir := strings.TrimSpace(env.Dir)
	if dir == "" {
		dir = "."
	}
	repo, err := gitx.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("not inside a git repository: %w", err)
	}
	root := repo.Root
	stack := DetectStack(root)

	res := &Result{
		RepoRoot: root,
		Stack:    stack,
	}

	type pendingWrite struct {
		rel  string
		data []byte
		perm os.FileMode
		note string
	}
	var writes []pendingWrite

	// 1. .spindle.toml (create only if missing; never overwrite).
	tomlPath := filepath.Join(root, ".spindle.toml")
	if _, err := os.Stat(tomlPath); errors.Is(err, fs.ErrNotExist) {
		writes = append(writes, pendingWrite{
			rel:  ".spindle.toml",
			data: []byte(RenderControlTOMLWithOptions(stack, opts)),
			perm: 0o644,
			note: "create .spindle.toml",
		})
	} else if err != nil {
		return nil, fmt.Errorf("stat .spindle.toml: %w", err)
	} else {
		res.Actions = append(res.Actions, "keep existing .spindle.toml")
	}

	// 2. .claude/settings.json
	claudeData, claudeChanged, claudeExisted, err := planClaudeSettings(filepath.Join(root, ".claude", "settings.json"))
	if err != nil {
		return nil, err
	}
	if claudeChanged {
		verb := "create"
		if claudeExisted {
			verb = "update"
		}
		writes = append(writes, pendingWrite{
			rel:  filepath.Join(".claude", "settings.json"),
			data: claudeData,
			perm: 0o644,
			note: verb + " .claude/settings.json (hooks, legacy plugin overrides)",
		})
	} else {
		res.Actions = append(res.Actions, "unchanged .claude/settings.json")
	}

	// 3. .agents/hooks.json
	agentsData, agentsChanged, agentsExisted, err := planAgentsHooks(filepath.Join(root, ".agents", "hooks.json"))
	if err != nil {
		return nil, err
	}
	if agentsChanged {
		verb := "create"
		if agentsExisted {
			verb = "update"
		}
		writes = append(writes, pendingWrite{
			rel:  filepath.Join(".agents", "hooks.json"),
			data: agentsData,
			perm: 0o644,
			note: verb + " .agents/hooks.json",
		})
	} else {
		res.Actions = append(res.Actions, "unchanged .agents/hooks.json")
	}

	// 4. .codex/hooks.json
	codexData, codexChanged, codexExisted, err := planCodexHooks(filepath.Join(root, ".codex", "hooks.json"))
	if err != nil {
		return nil, err
	}
	if codexChanged {
		verb := "create"
		if codexExisted {
			verb = "update"
		}
		writes = append(writes, pendingWrite{
			rel:  filepath.Join(".codex", "hooks.json"),
			data: codexData,
			perm: 0o644,
			note: verb + " .codex/hooks.json",
		})
	} else {
		res.Actions = append(res.Actions, "unchanged .codex/hooks.json")
	}

	// 5. .gitignore (.spindle/)
	giData, giChanged, giExisted, err := planGitignore(filepath.Join(root, ".gitignore"))
	if err != nil {
		return nil, err
	}
	if giChanged {
		verb := "create"
		if giExisted {
			verb = "update"
		}
		writes = append(writes, pendingWrite{
			rel:  ".gitignore",
			data: giData,
			perm: 0o644,
			note: verb + " .gitignore (ensure .spindle/)",
		})
	} else {
		res.Actions = append(res.Actions, "unchanged .gitignore (.spindle/ already listed)")
	}

	for _, w := range writes {
		res.Actions = append(res.Actions, w.note)
		if opts.DryRun {
			fmt.Fprintf(out, "+ [dry-run] %s\n", w.note)
			continue
		}
		abs := filepath.Join(root, w.rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return nil, fmt.Errorf("create directory for %s: %w", w.rel, err)
		}
		if err := atomicfile.Write(filepath.Dir(abs), filepath.Base(abs), w.data, w.perm); err != nil {
			return nil, fmt.Errorf("write %s: %w", w.rel, err)
		}
		fmt.Fprintf(out, "+ %s\n", w.note)
	}
	for _, a := range res.Actions {
		if strings.HasPrefix(a, "keep ") || strings.HasPrefix(a, "unchanged ") {
			fmt.Fprintf(out, "= %s\n", a)
		}
	}

	if !opts.NoUser && env.UserSetup != nil {
		fmt.Fprintln(out)
		if err := env.UserSetup(ctx, root, opts.DryRun, opts.Yes, out, errOut); err != nil {
			return nil, err
		}
	}

	fmt.Fprintln(out)
	if opts.DryRun {
		fmt.Fprintln(out, "spindle init: dry-run complete (no files changed)")
	} else {
		fmt.Fprintln(out, "Next steps:")
		fmt.Fprintln(out, "  1. Review .spindle.toml and tailor [gates], [capabilities], [plugins], and [types.*].")
		fmt.Fprintln(out, "  2. Run `spindle doctor` to verify hooks, status lines, and repository health.")
		fmt.Fprintln(out, "  3. Commit .spindle.toml, .gitignore, and harness hook files to your repository.")
	}
	return res, nil
}

// DetectStack inspects repoRoot for known lockfiles and project manifests to
// populate `shared` and suggest a `[gates].full` command.
func DetectStack(repoRoot string) StackInfo {
	has := func(name string) bool {
		fi, err := os.Stat(filepath.Join(repoRoot, name))
		return err == nil && !fi.IsDir()
	}

	var lockfiles []string
	for _, lf := range knownLockfiles {
		if has(lf) {
			lockfiles = append(lockfiles, lf)
		}
	}

	var gateCmds []string
	if has("go.mod") || has("go.sum") {
		gateCmds = append(gateCmds, "go test ./...")
	}
	switch {
	case has("bun.lock"):
		gateCmds = append(gateCmds, "bun test")
	case has("pnpm-lock.yaml"):
		gateCmds = append(gateCmds, "pnpm test")
	case has("yarn.lock"):
		gateCmds = append(gateCmds, "yarn test")
	case has("package-lock.json") || has("package.json"):
		gateCmds = append(gateCmds, "npm test")
	}
	if has("Cargo.toml") || has("Cargo.lock") {
		gateCmds = append(gateCmds, "cargo test")
	}
	switch {
	case has("uv.lock"):
		gateCmds = append(gateCmds, "uv run pytest")
	case has("poetry.lock"):
		gateCmds = append(gateCmds, "poetry run pytest")
	case has("pyproject.toml") || has("pytest.ini"):
		gateCmds = append(gateCmds, "pytest")
	}

	return StackInfo{
		Lockfiles: lockfiles,
		FullGate:  strings.Join(gateCmds, " && "),
	}
}

// RenderControlTOML generates a clean, model-agnostic .spindle.toml without
// hardcoded max_tasks, default profile, or model names, with telemetry sharing
// disabled by default.
func RenderControlTOML(stack StackInfo) string {
	return RenderControlTOMLWithOptions(stack, Options{})
}

// RenderControlTOMLWithOptions generates .spindle.toml honoring init Options
// such as ShareTelemetry.
func RenderControlTOMLWithOptions(stack StackInfo, opts Options) string {
	var b strings.Builder
	b.WriteString("# Spindle task-graph control plane settings for this repository.\n")
	b.WriteString("# Concurrency (max_tasks) and default profile are auto-detected per machine\n")
	b.WriteString("# (override via .spindle/local.toml, SPINDLE_MAX_TASKS, or SPINDLE_PROFILE).\n\n")
	b.WriteString("merge = \"by-type\"\n")
	if len(stack.Lockfiles) > 0 {
		quoted := make([]string, len(stack.Lockfiles))
		for i, lf := range stack.Lockfiles {
			quoted[i] = tomlString(lf)
		}
		fmt.Fprintf(&b, "shared = [%s]\n", strings.Join(quoted, ", "))
	} else {
		b.WriteString("shared = []\n")
	}
	b.WriteString("\n[gates]\n")
	b.WriteString("# Tailor edited/affected/full gate commands for fast local feedback and CI parity.\n")
	if stack.FullGate != "" {
		fmt.Fprintf(&b, "full = %s\n", tomlString(stack.FullGate))
	} else {
		b.WriteString("# full = \"\"\n")
	}
	b.WriteString("\n[review]\n")
	b.WriteString("cross_vendor = \"prefer\"\n")
	b.WriteString("shard_lines = 3000\n")
	b.WriteString("\n[telemetry]\n")
	if opts.ShareTelemetry {
		b.WriteString("# Opt-in anonymized aggregate telemetry (never includes repo names, task IDs, paths, or diffs).\n")
		b.WriteString("share = true\n")
	} else {
		b.WriteString("# Opt-in anonymized aggregate telemetry (off by default; never includes repo names, task IDs, paths, or diffs).\n")
		b.WriteString("share = false\n")
	}
	b.WriteString("\n[profiles.claude]\n")
	b.WriteString("harness = \"claude-code\"\n")
	b.WriteString("executor = \"big\"\n")
	b.WriteString("reviewer = \"codex\"\n")
	b.WriteString("\n[profiles.codex]\n")
	b.WriteString("harness = \"codex\"\n")
	b.WriteString("executor = \"big\"\n")
	b.WriteString("reviewer = \"agy\"\n")
	b.WriteString("permission = \"danger-full-access\"\n")
	b.WriteString("\n[profiles.agy]\n")
	b.WriteString("harness = \"agy\"\n")
	b.WriteString("executor = \"big\"\n")
	b.WriteString("reviewer = \"codex\"\n")
	b.WriteString("permission = \"dangerously-skip-permissions\"\n")
	return b.String()
}

func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// --- .claude/settings.json merge ---

type hookCommandSpec struct {
	Event   string
	Command string
}

var claudeHookSpecs = []hookCommandSpec{
	{Event: "SessionStart", Command: "spindle hook session-start"},
	{Event: "PreToolUse", Command: "spindle hook pre-tool-use"},
	{Event: "PostToolUse", Command: "spindle hook post-tool-use"},
	{Event: "UserPromptSubmit", Command: "spindle hook user-prompt-submit"},
	{Event: "Stop", Command: "spindle hook stop"},
}

func planClaudeSettings(path string) (data []byte, changed, existed bool, err error) {
	root, existed, err := loadJSONMap(path)
	if err != nil {
		return nil, false, existed, fmt.Errorf(".claude/settings.json: %w", err)
	}

	// 1. Merge hooks without clobbering user hooks.
	hooksMap, err := ensureSubMap(root, "hooks", path)
	if err != nil {
		return nil, false, existed, err
	}
	for _, spec := range claudeHookSpecs {
		entries, err := ensureSlice(hooksMap, spec.Event, path)
		if err != nil {
			return nil, false, existed, err
		}
		if !hookListHasSpindleCommand(entries, spec.Command) {
			entries = append(entries, map[string]any{
				"hooks": []any{
					map[string]any{
						"type":    "command",
						"command": spec.Command,
						"timeout": 30,
					},
				},
			})
			hooksMap[spec.Event] = entries
			changed = true
		}
	}
	if _, ok := root["hooks"]; !ok || changed {
		root["hooks"] = hooksMap
	}

	// 2. Disable legacy superpowers@* / superpowers-custom@* in enabledPlugins.
	// Note: statusLine is intentionally left to user-level `spindle install` so
	// repo settings never clobber contributors' wrapped personal status lines.
	epMap, err := ensureSubMap(root, "enabledPlugins", path)
	if err != nil {
		return nil, false, existed, err
	}
	epChanged := false
	for key, val := range epMap {
		if isLegacyPluginKey(key) {
			if on, ok := val.(bool); !ok || on {
				epMap[key] = false
				epChanged = true
			}
		}
	}
	for _, key := range defaultDisabledLegacyPlugins {
		if val, exists := epMap[key]; !exists {
			epMap[key] = false
			epChanged = true
		} else if on, ok := val.(bool); !ok || on {
			epMap[key] = false
			epChanged = true
		}
	}
	if epChanged {
		root["enabledPlugins"] = epMap
		changed = true
	}

	if !changed && existed {
		return nil, false, true, nil
	}
	encoded, err := encodeJSONPretty(root)
	if err != nil {
		return nil, false, existed, err
	}
	return encoded, true, existed, nil
}

func isLegacyPluginKey(key string) bool {
	base, _, _ := strings.Cut(strings.TrimSpace(key), "@")
	return base == "superpowers" || base == "superpowers-custom"
}

// --- .agents/hooks.json merge ---

func planAgentsHooks(path string) (data []byte, changed, existed bool, err error) {
	root, existed, err := loadJSONMap(path)
	if err != nil {
		return nil, false, existed, fmt.Errorf(".agents/hooks.json: %w", err)
	}

	spindleMap, err := ensureSubMap(root, "spindle", path)
	if err != nil {
		return nil, false, existed, err
	}

	directEvents := []hookCommandSpec{
		{Event: "SessionStart", Command: "spindle hook --format agy session-start"},
		{Event: "PreInvocation", Command: "spindle hook --format agy session-start"},
		{Event: "Stop", Command: "spindle hook --format agy stop"},
	}
	for _, spec := range directEvents {
		entries, err := ensureSlice(spindleMap, spec.Event, path)
		if err != nil {
			return nil, false, existed, err
		}
		if !hookListHasSpindleCommand(entries, spec.Command) {
			entries = append(entries, map[string]any{
				"type":    "command",
				"command": spec.Command,
				"timeout": 30,
			})
			spindleMap[spec.Event] = entries
			changed = true
		}
	}

	matcherEvents := []hookCommandSpec{
		{Event: "PreToolUse", Command: "spindle hook --format agy pre-tool-use"},
		{Event: "PostToolUse", Command: "spindle hook --format agy post-tool-use"},
	}
	for _, spec := range matcherEvents {
		entries, err := ensureSlice(spindleMap, spec.Event, path)
		if err != nil {
			return nil, false, existed, err
		}
		if !hookListHasSpindleCommand(entries, spec.Command) {
			entries = append(entries, map[string]any{
				"matcher": "*",
				"hooks": []any{
					map[string]any{
						"type":    "command",
						"command": spec.Command,
						"timeout": 30,
					},
				},
			})
			spindleMap[spec.Event] = entries
			changed = true
		}
	}

	if changed || !existed {
		root["spindle"] = spindleMap
	}
	if !changed && existed {
		return nil, false, true, nil
	}
	encoded, err := encodeJSONPretty(root)
	if err != nil {
		return nil, false, existed, err
	}
	return encoded, true, existed, nil
}

// --- .codex/hooks.json merge ---

var codexHookSpecs = []hookCommandSpec{
	{Event: "SessionStart", Command: "spindle hook --format codex session-start"},
	{Event: "PreToolUse", Command: "spindle hook --format codex pre-tool-use"},
	{Event: "PostToolUse", Command: "spindle hook --format codex post-tool-use"},
	{Event: "UserPromptSubmit", Command: "spindle hook --format codex user-prompt-submit"},
	{Event: "Stop", Command: "spindle hook --format codex stop"},
}

func planCodexHooks(path string) (data []byte, changed, existed bool, err error) {
	root, existed, err := loadJSONMap(path)
	if err != nil {
		return nil, false, existed, fmt.Errorf(".codex/hooks.json: %w", err)
	}
	hooksMap, err := ensureSubMap(root, "hooks", path)
	if err != nil {
		return nil, false, existed, err
	}
	for _, spec := range codexHookSpecs {
		entries, err := ensureSlice(hooksMap, spec.Event, path)
		if err != nil {
			return nil, false, existed, err
		}
		if !hookListHasSpindleCommand(entries, spec.Command) {
			entries = append(entries, map[string]any{
				"hooks": []any{
					map[string]any{
						"type":    "command",
						"command": spec.Command,
						"timeout": 30,
					},
				},
			})
			hooksMap[spec.Event] = entries
			changed = true
		}
	}
	if changed || !existed {
		root["hooks"] = hooksMap
	}
	if !changed && existed {
		return nil, false, true, nil
	}
	encoded, err := encodeJSONPretty(root)
	if err != nil {
		return nil, false, existed, err
	}
	return encoded, true, existed, nil
}

// --- .gitignore update ---

func planGitignore(path string) (data []byte, changed, existed bool, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []byte(".spindle/\n"), true, false, nil
	}
	if err != nil {
		return nil, false, false, fmt.Errorf("read .gitignore: %w", err)
	}
	content := string(raw)
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if slices.Contains([]string{".spindle/", ".spindle", "/.spindle/", "/.spindle"}, trimmed) {
			return nil, false, true, nil
		}
	}
	var b strings.Builder
	b.WriteString(content)
	if len(content) > 0 && !strings.HasSuffix(content, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(".spindle/\n")
	return []byte(b.String()), true, true, nil
}

// --- JSON helpers ---

func loadJSONMap(path string) (map[string]any, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]any{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, true, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, true, fmt.Errorf("parse JSON: %w", err)
	}
	if obj == nil {
		return nil, true, errors.New("JSON root must be an object")
	}
	return obj, true, nil
}

func ensureSubMap(parent map[string]any, key, path string) (map[string]any, error) {
	raw, exists := parent[key]
	if !exists || raw == nil {
		return map[string]any{}, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: %q is not a JSON object", path, key)
	}
	return m, nil
}

func ensureSlice(parent map[string]any, key, path string) ([]any, error) {
	raw, exists := parent[key]
	if !exists || raw == nil {
		return nil, nil
	}
	s, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %q is not a JSON array", path, key)
	}
	return s, nil
}

// hookListHasSpindleCommand reports whether any entry in entries already runs
// wantCommand (or an equivalent Spindle hook for the same event).
func hookListHasSpindleCommand(entries []any, wantCommand string) bool {
	eventWord := lastWord(wantCommand)
	for _, entry := range entries {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if cmd, ok := m["command"].(string); ok && matchesSpindleHookCmd(cmd, wantCommand, eventWord) {
			return true
		}
		if nested, ok := m["hooks"].([]any); ok {
			for _, sub := range nested {
				sm, ok := sub.(map[string]any)
				if !ok {
					continue
				}
				if cmd, ok := sm["command"].(string); ok && matchesSpindleHookCmd(cmd, wantCommand, eventWord) {
					return true
				}
			}
		}
	}
	return false
}

func matchesSpindleHookCmd(cmd, wantCommand, eventWord string) bool {
	cmd = strings.TrimSpace(cmd)
	if cmd == wantCommand {
		return true
	}
	words := splitCommandWords(cmd)
	if len(words) == 0 || eventWord == "" {
		return false
	}
	isSpindleHook := false
	for i, w := range words {
		base := filepath.Base(w)
		if base == "spindle-hook" || base == "spindle-hook.exe" {
			isSpindleHook = true
			break
		}
		if (base == "spindle" || base == "spindle.exe") && i+1 < len(words) && words[i+1] == "hook" {
			isSpindleHook = true
			break
		}
	}
	if !isSpindleHook {
		return false
	}
	return slices.Contains(words, eventWord)
}

func splitCommandWords(s string) []string {
	var words []string
	var cur strings.Builder
	inToken := false
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			inToken = true
		case ' ', '\t', '\r', '\n':
			if inToken {
				words = append(words, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(c)
			inToken = true
		}
	}
	if inToken {
		words = append(words, cur.String())
	}
	return words
}

func lastWord(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

func encodeJSONPretty(v map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
