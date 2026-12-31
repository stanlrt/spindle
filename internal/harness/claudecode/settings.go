// Package claudecode adapts spindle to Claude Code: settings files, plugin
// identifiers and the harness CLI strings.
package claudecode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/statusline"
)

const PluginKey = "spindle@spindle"

// CLI is the name of the harness command-line tool.
const CLI = "claude"

// AllowRules are the permission rules install adds. They cover the spindle
// subcommands that act only on spindle's own run state and jobs. `spindle
// run` is left out because `spindle run -- <cmd>` runs any command; `spindle
// install` and `spindle doctor --fix` are left out because they edit user
// settings. A trailing " *" also matches the bare command; the doctor rule
// has none, so `spindle doctor --fix` still prompts. Change the list here
// only; install prints it as the consent line.
var AllowRules = []string{
	"Bash(spindle status *)",
	"Bash(spindle next *)",
	"Bash(spindle done *)",
	"Bash(spindle check *)",
	"Bash(spindle check-ask *)",
	"Bash(spindle template *)",
	"Bash(spindle ask *)",
	"Bash(spindle jobs *)",
	"Bash(spindle doctor)",
	"Bash(spindle plan check *)",
	"Bash(spindle statusline *)",
	"Bash(spindle start *)",
	"Bash(spindle new *)",
	"Bash(spindle stop *)",
	"Bash(spindle logs *)",
}

var LegacyPlugins = []string{"superpowers", "superpowers-custom"}

// DefaultRefreshSeconds is the statusLine.refreshInterval install sets when
// the user has none. Change the default here only.
const DefaultRefreshSeconds = 15

// AutoBackgroundEnv is the Claude Code environment variable that moves a
// main-agent shell command to the background after AutoBackgroundTimeoutMS
// milliseconds.
const (
	AutoBackgroundEnv       = "CLAUDE_CODE_AUTO_BACKGROUND_TIMEOUT_MS"
	AutoBackgroundTimeoutMS = "5000"
)

// DisableBackgroundEnv is the Claude Code environment variable that switches
// off background commands entirely.
const DisableBackgroundEnv = "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS"

// TrustConfigPath is $CLAUDE_CONFIG_DIR/.claude.json, else <home>/.claude.json.
func TrustConfigPath(getenv func(string) string, home string) string {
	if d := getenv("CLAUDE_CONFIG_DIR"); d != "" {
		if abs, err := filepath.Abs(d); err == nil {
			d = abs
		}
		return filepath.Join(d, ".claude.json")
	}
	return filepath.Join(home, ".claude.json")
}

// SettingsPath is $CLAUDE_CONFIG_DIR/settings.json, else
// <home>/.claude/settings.json. A relative CLAUDE_CONFIG_DIR is made absolute
// against the working directory, so every path spindle stores is absolute.
func SettingsPath(getenv func(string) string, home string) string {
	if d := getenv("CLAUDE_CONFIG_DIR"); d != "" {
		if abs, err := filepath.Abs(d); err == nil {
			d = abs
		}
		return filepath.Join(d, "settings.json")
	}
	return filepath.Join(home, ".claude", "settings.json")
}

// SettingsFiles is SettingsPath, then <repoRoot>/.claude/settings.json and
// <repoRoot>/.claude/settings.local.json; repoRoot "" gives only the first.
func SettingsFiles(getenv func(string) string, home, repoRoot string) []string {
	files := []string{SettingsPath(getenv, home)}
	if repoRoot != "" {
		files = append(files,
			filepath.Join(repoRoot, ".claude", "settings.json"),
			filepath.Join(repoRoot, ".claude", "settings.local.json"))
	}
	return files
}

// DisableHint is the command that disables the plugin key.
func DisableHint(key string) string { return CLI + " plugin disable " + key }

// MarketplaceAddArgs are the claude arguments that add a marketplace source.
func MarketplaceAddArgs(src string) []string { return []string{"plugin", "marketplace", "add", src} }

// InstallArgs are the claude arguments that install the spindle plugin.
func InstallArgs() []string { return []string{"plugin", "install", PluginKey} }

// EnableArgs are the claude arguments that enable the installed spindle plugin.
func EnableArgs() []string { return []string{"plugin", "enable", PluginKey} }

// IsLegacyPluginKey reports whether key names a legacy plugin (whose part
// before '@' is in LegacyPlugins), regardless of marketplace suffix.
func IsLegacyPluginKey(key string) bool {
	name, _, _ := strings.Cut(key, "@")
	for _, l := range LegacyPlugins {
		if name == l {
			return true
		}
	}
	return false
}

// LegacyKeys lists the enabled keys whose part before '@' is in LegacyPlugins, sorted.
func LegacyKeys(enabled map[string]bool) []string {
	var out []string
	for key, on := range enabled {
		if !on {
			continue
		}
		if IsLegacyPluginKey(key) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// LegacyFinding describes a legacy plugin that is effectively enabled after
// applying Claude Code's settings precedence (repo settings.local.json >
// repo settings.json > user settings.json).
type LegacyFinding struct {
	Key  string
	Path string
}

type member struct {
	key string
	val json.RawMessage
}

// object is a JSON object that keeps member order.
type object []member

func parseObject(raw []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not a JSON object")
	}
	obj := object{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		obj = append(obj, member{kt.(string), v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("trailing data after JSON object")
	}
	return obj, nil
}

func (o object) get(key string) (json.RawMessage, bool) {
	for i := len(o) - 1; i >= 0; i-- {
		if o[i].key == key {
			return o[i].val, true
		}
	}
	return nil, false
}

func (o *object) set(key string, val json.RawMessage) {
	for i := len(*o) - 1; i >= 0; i-- {
		if (*o)[i].key == key {
			(*o)[i].val = val
			return
		}
	}
	*o = append(*o, member{key, val})
}

func (o *object) remove(key string) {
	for i := len(*o) - 1; i >= 0; i-- {
		if (*o)[i].key == key {
			*o = append((*o)[:i], (*o)[i+1:]...)
			return
		}
	}
}

func (o object) marshal() []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(m.key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(m.val)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// Settings is one Claude Code settings.json, edited in place.
type Settings struct {
	Path string
	root object
}

// Load reads path; a missing file is an empty object.
func Load(path string) (*Settings, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &Settings{Path: path, root: object{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claudecode: read %s: %w", path, err)
	}
	root, err := parseObject(data)
	if err != nil {
		return nil, fmt.Errorf("claudecode: %s: %w", path, err)
	}
	s := &Settings{Path: path, root: root}
	if err := s.checkTypes(); err != nil {
		return nil, fmt.Errorf("claudecode: %s: %w", path, err)
	}
	return s, nil
}

// checkTypes rejects the members spindle edits when they have the wrong type
// (null counts as absent), so a save never replaces user data.
func (s *Settings) checkTypes() error {
	for _, key := range []string{"permissions", "statusLine", "enabledPlugins", "env"} {
		raw, ok := s.root.get(key)
		if !ok || isNull(raw) {
			continue
		}
		o, err := parseObject(raw)
		if err != nil {
			return fmt.Errorf("%q is not an object", key)
		}
		if key == "permissions" {
			if a, ok := o.get("allow"); ok && !isNull(a) {
				var list []json.RawMessage
				if json.Unmarshal(a, &list) != nil {
					return errors.New(`"permissions.allow" is not an array`)
				}
			}
		}
	}
	return nil
}

func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

// Save writes the file atomically, indented with two spaces. An existing
// file keeps its mode; a new file gets 0644. A symlinked file is written
// through the link, so the link survives; a dangling link is an error and
// nothing is written.
func (s *Settings) Save() error {
	var out bytes.Buffer
	if err := json.Indent(&out, s.root.marshal(), "", "  "); err != nil {
		return fmt.Errorf("claudecode: %s: %w", s.Path, err)
	}
	out.WriteByte('\n')
	target, perm := s.Path, os.FileMode(0o644)
	if _, err := os.Lstat(s.Path); err == nil {
		resolved, err := filepath.EvalSymlinks(s.Path)
		if err != nil {
			return fmt.Errorf("claudecode: %s: resolve link: %w", s.Path, err)
		}
		fi, err := os.Stat(resolved)
		if err != nil {
			return fmt.Errorf("claudecode: %s: %w", s.Path, err)
		}
		target, perm = resolved, fi.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("claudecode: %s: %w", s.Path, err)
	} else if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
		return fmt.Errorf("claudecode: %w", err)
	}
	if err := state.WriteFileAtomicMode(filepath.Dir(target), filepath.Base(target), out.Bytes(), perm); err != nil {
		return fmt.Errorf("claudecode: %s: %w", s.Path, err)
	}
	return nil
}

// sub returns the named member as an object; ok is false when it is absent or
// not an object.
func (s *Settings) sub(key string) (object, bool) {
	raw, ok := s.root.get(key)
	if !ok {
		return nil, false
	}
	o, err := parseObject(raw)
	if err != nil {
		return nil, false
	}
	return o, true
}

func (s *Settings) setSub(key string, o object) { s.root.set(key, o.marshal()) }

func (s *Settings) allowList() []json.RawMessage {
	perms, ok := s.sub("permissions")
	if !ok {
		return nil
	}
	raw, ok := perms.get("allow")
	if !ok {
		return nil
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	return list
}

// HasAllow reports whether permissions.allow contains rule.
func (s *Settings) HasAllow(rule string) bool {
	for _, raw := range s.allowList() {
		var v string
		if json.Unmarshal(raw, &v) == nil && v == rule {
			return true
		}
	}
	return false
}

// AddAllow appends rule to permissions.allow once.
func (s *Settings) AddAllow(rule string) {
	if s.HasAllow(rule) {
		return
	}
	list := append(s.allowList(), mustJSON(rule))
	arr := joinRaw(list)
	perms, ok := s.sub("permissions")
	if !ok {
		perms = object{}
	}
	perms.set("allow", arr)
	s.setSub("permissions", perms)
}

// joinRaw joins elements into an array without touching their bytes.
func joinRaw(list []json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('[')
	for i, e := range list {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(e)
	}
	b.WriteByte(']')
	return b.Bytes()
}

// mustJSON encodes v without HTML escaping.
func mustJSON(v any) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

func (s *Settings) statusLine() object {
	o, _ := s.sub("statusLine")
	return o
}

// StatusLine returns the statusLine type and command.
func (s *Settings) StatusLine() (typ, command string, ok bool) {
	o, ok := s.sub("statusLine")
	if !ok {
		return "", "", false
	}
	if raw, has := o.get("type"); has {
		json.Unmarshal(raw, &typ)
	}
	if raw, has := o.get("command"); has {
		json.Unmarshal(raw, &command)
	}
	return typ, command, true
}

// IsCommandType reports whether a statusLine type is a command line: "command",
// or "" (Claude Code's default). It is the one place this rule lives.
func IsCommandType(typ string) bool {
	return typ == "command" || typ == ""
}

// CommandStatusline returns the statusLine command and true when statusLine
// is a command line with a non-empty command (see IsCommandType). Only doctor
// calls it, to decide whether the user's own command statusline embeds spindle.
// Install applies the same rule through IsCommandType, because it needs typ
// for its note.
func (s *Settings) CommandStatusline() (cmd string, ok bool) {
	typ, cmd, has := s.StatusLine()
	return cmd, has && IsCommandType(typ) && cmd != ""
}

// SetStatusLineCommand sets statusLine to {"type":"command","command":...},
// keeping other statusLine keys.
func (s *Settings) SetStatusLineCommand(command string) {
	o := s.statusLine()
	o.set("type", mustJSON("command"))
	o.set("command", mustJSON(command))
	s.setSub("statusLine", o)
}

// StatusLineRefresh returns statusLine.refreshInterval.
func (s *Settings) StatusLineRefresh() (seconds int, ok bool) {
	raw, has := s.statusLine().get("refreshInterval")
	if !has || json.Unmarshal(raw, &seconds) != nil {
		return 0, false
	}
	return seconds, true
}

// SetStatusLineRefresh sets statusLine.refreshInterval only when it is
// absent; it reports whether it changed anything.
func (s *Settings) SetStatusLineRefresh(seconds int) bool {
	o := s.statusLine()
	if _, has := o.get("refreshInterval"); has {
		return false
	}
	o.set("refreshInterval", mustJSON(seconds))
	s.setSub("statusLine", o)
	return true
}

// UnsetStatusLineRefresh removes statusLine.refreshInterval only when it
// equals seconds; it reports whether it changed anything.
func (s *Settings) UnsetStatusLineRefresh(seconds int) bool {
	cur, ok := s.StatusLineRefresh()
	if !ok || cur != seconds {
		return false
	}
	o := s.statusLine()
	o.remove("refreshInterval")
	s.setSub("statusLine", o)
	return true
}

// SpindleStatusline parses the statusLine command with
// statusline.SelfCommand: ok when it runs spindle's statusline, with the
// binary path and the text after it.
func (s *Settings) SpindleStatusline(exe string) (bin, rest string, ok bool) {
	_, command, has := s.StatusLine()
	if !has {
		return "", "", false
	}
	return statusline.SelfCommand(command, exe)
}

// ShowsSpindle reports whether the statusLine command runs spindle's
// statusline (see statusline.SelfCommand). Install and doctor both use it.
func (s *Settings) ShowsSpindle(exe string) bool {
	_, _, ok := s.SpindleStatusline(exe)
	return ok
}

// EnabledPlugins returns the enabledPlugins members that hold a boolean.
func (s *Settings) EnabledPlugins() map[string]bool {
	out := map[string]bool{}
	o, ok := s.sub("enabledPlugins")
	if !ok {
		return out
	}
	for _, m := range o {
		var b bool
		if json.Unmarshal(m.val, &b) == nil {
			out[m.key] = b
		}
	}
	return out
}

// LegacyEnabled returns the sorted legacy plugin keys currently set to true in
// this settings file.
func (s *Settings) LegacyEnabled() []string {
	return LegacyKeys(s.EnabledPlugins())
}

// SetEnabledPlugin sets enabledPlugins[key] = enabled while preserving all
// other top-level and enabledPlugins members and their order.
func (s *Settings) SetEnabledPlugin(key string, enabled bool) {
	o, ok := s.sub("enabledPlugins")
	if !ok {
		o = object{}
	}
	o.set(key, mustJSON(enabled))
	s.setSub("enabledPlugins", o)
}

// HasRepoSpindleHooks reports whether the settings file explicitly wires
// repo-level Spindle hooks ("spindle-hook" or "spindle hook", including quoted
// binary paths such as "'/usr/local/bin/spindle' hook ...") under "hooks".
func (s *Settings) HasRepoSpindleHooks() bool {
	raw, ok := s.root.get("hooks")
	if !ok || isNull(raw) {
		return false
	}
	var events map[string][]struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &events); err != nil {
		return false
	}
	for _, entries := range events {
		for _, entry := range entries {
			for _, h := range entry.Hooks {
				if isSpindleHookCommand(h.Command) {
					return true
				}
			}
		}
	}
	return false
}

func isSpindleHookCommand(cmd string) bool {
	if isBoundaryMatch(cmd, "spindle-hook") {
		return true
	}
	for _, pattern := range []string{
		"spindle hook",
		"spindle' hook",
		`spindle" hook`,
		"spindle.exe hook",
		"spindle.exe' hook",
		`spindle.exe" hook`,
	} {
		if isBoundaryMatch(cmd, pattern) {
			return true
		}
	}
	return false
}

func isBoundaryMatch(s, needle string) bool {
	for start := 0; start < len(s); {
		idx := strings.Index(s[start:], needle)
		if idx < 0 {
			return false
		}
		pos := start + idx
		if pos == 0 {
			return true
		}
		prev := s[pos-1]
		if prev == '/' || prev == '\\' || prev == '\'' || prev == '"' || prev == ' ' || prev == '\t' || prev == ';' || prev == '&' || prev == '|' {
			return true
		}
		start = pos + 1
	}
	return false
}

// DisableLegacyPlugins sets every enabled legacy plugin in settingsPath to
// false and saves atomically. When settingsPath does not exist or has no
// enabled legacy plugins, it performs no disk write and returns nil, nil.
func DisableLegacyPlugins(settingsPath string) (disabled []string, err error) {
	if settingsPath == "" {
		return nil, nil
	}
	if _, err := os.Stat(settingsPath); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	s, err := Load(settingsPath)
	if err != nil {
		return nil, err
	}
	keys := s.LegacyEnabled()
	if len(keys) == 0 {
		return nil, nil
	}
	for _, key := range keys {
		s.SetEnabledPlugin(key, false)
	}
	if err := s.Save(); err != nil {
		return nil, err
	}
	return keys, nil
}

// effectiveLegacyEnabledFrom computes the effectively enabled legacy plugins
// across settings loaded in lowest-to-highest precedence order.
func effectiveLegacyEnabledFrom(loaded []*Settings) []LegacyFinding {
	effective := map[string]string{}
	for _, s := range loaded {
		if s == nil {
			continue
		}
		for key, on := range s.EnabledPlugins() {
			if !IsLegacyPluginKey(key) {
				continue
			}
			if on {
				effective[key] = s.Path
			} else {
				delete(effective, key)
			}
		}
	}
	if len(effective) == 0 {
		return nil
	}
	keys := make([]string, 0, len(effective))
	for k := range effective {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]LegacyFinding, 0, len(keys))
	for _, k := range keys {
		out = append(out, LegacyFinding{Key: k, Path: effective[k]})
	}
	return out
}

// EffectiveLegacyEnabled returns the legacy plugins that are effectively
// enabled for repoRoot under Claude Code's settings precedence:
// <repoRoot>/.claude/settings.local.json > <repoRoot>/.claude/settings.json >
// userSettingsPath.
func EffectiveLegacyEnabled(repoRoot, userSettingsPath string) []LegacyFinding {
	var userSettings *Settings
	if userSettingsPath != "" {
		if us, err := Load(userSettingsPath); err == nil {
			userSettings = us
		}
	}
	return EffectiveLegacyEnabledWithUser(repoRoot, userSettings)
}

// EffectiveLegacyEnabledWithUser is EffectiveLegacyEnabled using an already
// loaded (and possibly modified in-memory) user Settings object instead of
// re-reading userSettingsPath from disk.
func EffectiveLegacyEnabledWithUser(repoRoot string, userSettings *Settings) []LegacyFinding {
	var loaded []*Settings
	if userSettings != nil {
		loaded = append(loaded, userSettings)
	}
	if repoRoot != "" {
		for _, p := range []string{
			filepath.Join(repoRoot, ".claude", "settings.json"),
			filepath.Join(repoRoot, ".claude", "settings.local.json"),
		} {
			if s, err := Load(p); err == nil {
				loaded = append(loaded, s)
			}
		}
	}
	return effectiveLegacyEnabledFrom(loaded)
}

// DisableLegacyPluginsForRepo ensures no legacy plugin enabled in
// userSettingsPath, <repoRoot>/.claude/settings.json, or
// <repoRoot>/.claude/settings.local.json remains effectively enabled in
// repoRoot. It inspects userSettingsPath and <repoRoot>/.claude/settings.json
// read-only and writes explicit false overrides only to
// <repoRoot>/.claude/settings.local.json (atomically, preserving all existing
// fields). When nothing is effectively enabled, it performs zero disk writes.
func DisableLegacyPluginsForRepo(repoRoot, userSettingsPath string) (disabled []string, err error) {
	if repoRoot == "" {
		return nil, nil
	}
	localPath := filepath.Join(repoRoot, ".claude", "settings.local.json")
	localSettings, err := Load(localPath)
	if err != nil {
		return nil, err
	}
	var loaded []*Settings
	if userSettingsPath != "" {
		if us, uerr := Load(userSettingsPath); uerr == nil {
			loaded = append(loaded, us)
		}
	}
	repoPath := filepath.Join(repoRoot, ".claude", "settings.json")
	if rs, rerr := Load(repoPath); rerr == nil {
		loaded = append(loaded, rs)
	}
	loaded = append(loaded, localSettings)

	findings := effectiveLegacyEnabledFrom(loaded)
	if len(findings) == 0 {
		return nil, nil
	}
	disabled = make([]string, 0, len(findings))
	for _, f := range findings {
		localSettings.SetEnabledPlugin(f.Key, false)
		disabled = append(disabled, f.Key)
	}
	if err := localSettings.Save(); err != nil {
		return nil, err
	}
	return disabled, nil
}

// HasEnv reports whether env.<key> is present and not null (even if not a JSON
// string).
func (s *Settings) HasEnv(key string) bool {
	_, ok := s.EnvRaw(key)
	return ok
}

// EnvRaw returns the raw JSON value of env.<key> when it is present and not null.
func (s *Settings) EnvRaw(key string) (json.RawMessage, bool) {
	o, ok := s.sub("env")
	if !ok {
		return nil, false
	}
	raw, has := o.get(key)
	if !has || isNull(raw) {
		return nil, false
	}
	return bytes.TrimSpace(raw), true
}

// Env returns env.<key> when it is set as a JSON string.
func (s *Settings) Env(key string) (string, bool) {
	raw, ok := s.EnvRaw(key)
	if !ok {
		return "", false
	}
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return "", false
	}
	return v, true
}

// SetEnvDefault sets env.<key> to value only when key is absent (or null) in
// env, preserving any existing value. It reports whether it changed anything.
func (s *Settings) SetEnvDefault(key, value string) bool {
	o, ok := s.sub("env")
	if !ok {
		o = object{}
	}
	if raw, has := o.get(key); has && !isNull(raw) {
		return false
	}
	o.set(key, mustJSON(value))
	s.setSub("env", o)
	return true
}

// Bool returns a top-level boolean setting when present and boolean.
func (s *Settings) Bool(key string) (bool, bool) {
	raw, ok := s.root.get(key)
	if !ok || isNull(raw) {
		return false, false
	}
	var b bool
	if json.Unmarshal(raw, &b) != nil {
		return false, false
	}
	return b, true
}
