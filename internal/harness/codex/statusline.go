// Package codex manages Codex CLI status-line MCP provider installation and
// surgical config.toml wiring.
package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/atomicfile"
)

const (
	// CLI is the name of the Codex command-line tool.
	CLI = "codex"
	// CodexHomeEnv overrides the default ~/.codex directory.
	CodexHomeEnv = "CODEX_HOME"
	// ConfigFileName is the Codex CLI configuration file name.
	ConfigFileName = "config.toml"
	// ProviderScriptName is the MCP statusline provider script name.
	ProviderScriptName = "spindle-statusline-provider.cjs"
	// WrappedFileName stores a previously configured Codex status_line_provider.
	WrappedFileName = "spindle-statusline-wrapped.json"
	// MCPServerName is the MCP server key registered in config.toml.
	MCPServerName = "spindle-statusline"
	// MCPToolName is the tool name exposed by the Spindle statusline provider.
	MCPToolName = "statusline"
)

// StatuslineOptions controls Codex statusline discovery and installation.
type StatuslineOptions struct {
	Getenv   func(string) string
	Home     string
	LookPath func(string) (string, error) // nil defaults to exec.LookPath
}

// StatuslinePlan describes the exact changes required to wire Spindle into
// Codex's status-line MCP provider. Call Apply to persist atomically.
type StatuslinePlan struct {
	Skipped     bool
	NeedsChange bool
	ConfigDir   string
	ConfigPath  string
	ScriptPath  string
	WrappedPath string
	WrapServer  string
	Summary     []string

	writeScript  bool
	writeWrapped bool
	writeConfig  bool
	wrappedData  []byte
	configData   []byte
}

// StatuslineCheckState describes the live status of Codex's statusline wiring
// for spindle doctor.
type StatuslineCheckState struct {
	Skipped    bool
	Configured bool
	ConfigDir  string
	ConfigPath string
	ScriptPath string
	Detail     string
}

type wrappedProvider struct {
	Server  string            `json:"server"`
	Tool    string            `json:"tool"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
}

// ConfigDir resolves the Codex configuration directory, respecting CODEX_HOME
// before falling back to <home>/.codex.
func ConfigDir(getenv func(string) string, home string) string {
	if getenv != nil {
		if d := strings.TrimSpace(getenv(CodexHomeEnv)); d != "" {
			if abs, err := filepath.Abs(d); err == nil {
				return abs
			}
			return filepath.Clean(d)
		}
	}
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// ShouldConfigure reports whether Codex statusline setup should run: it
// fast-skips when codex is not on PATH and CODEX_HOME does not exist.
func ShouldConfigure(opts StatuslineOptions) (string, bool) {
	dir := ConfigDir(opts.Getenv, opts.Home)
	if dir == "" {
		return "", false
	}
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		return dir, true
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if bin, err := lookPath(CLI); err == nil && strings.TrimSpace(bin) != "" {
		return dir, true
	}
	return dir, false
}

// PlanStatusline inspects Codex's config directory and config.toml without
// writing anything and validates the planned TOML before returning.
func PlanStatusline(opts StatuslineOptions) (*StatuslinePlan, error) {
	dir, ok := ShouldConfigure(opts)
	if !ok {
		return &StatuslinePlan{Skipped: true, ConfigDir: dir}, nil
	}
	plan := &StatuslinePlan{
		ConfigDir:   dir,
		ConfigPath:  filepath.Join(dir, ConfigFileName),
		ScriptPath:  filepath.Join(dir, ProviderScriptName),
		WrappedPath: filepath.Join(dir, WrappedFileName),
	}

	rawConfig, exists, err := readOptionalFile(plan.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("codex statusline: read %s: %w", plan.ConfigPath, err)
	}
	parsed := map[string]any{}
	if exists && len(bytes.TrimSpace(rawConfig)) > 0 {
		if _, derr := toml.Decode(string(rawConfig), &parsed); derr != nil {
			return nil, fmt.Errorf("codex statusline: parse %s: %w", plan.ConfigPath, derr)
		}
	}

	if scriptNeedsWrite(plan.ScriptPath, []byte(providerScriptSource)) {
		plan.writeScript = true
		plan.NeedsChange = true
		plan.Summary = append(plan.Summary, "install codex statusline MCP provider "+plan.ScriptPath)
	}

	if !isConfigFullyWired(parsed, plan.ScriptPath) {
		if wp, ok := extractForeignProvider(parsed); ok {
			wb, merr := marshalJSONPretty(wp)
			if merr != nil {
				return nil, fmt.Errorf("codex statusline: encode wrapped provider: %w", merr)
			}
			plan.WrapServer = wp.Server
			plan.writeWrapped = true
			plan.wrappedData = wb
			plan.Summary = append(plan.Summary, fmt.Sprintf("wrap existing codex status_line_provider %q in %s", wp.Server, plan.WrappedPath))
		}

		edited := editConfigTOML(string(rawConfig), plan.ScriptPath)
		validated := map[string]any{}
		if _, verr := toml.Decode(edited, &validated); verr != nil {
			return nil, fmt.Errorf("codex statusline: edited config.toml failed validation: %w", verr)
		}
		if !isConfigFullyWired(validated, plan.ScriptPath) {
			return nil, fmt.Errorf("codex statusline: edited config.toml missing expected statusline settings")
		}
		plan.writeConfig = true
		plan.configData = []byte(edited)
		plan.NeedsChange = true
		action := "configure"
		if exists {
			action = "update"
		}
		plan.Summary = append(plan.Summary, fmt.Sprintf("%s codex statusline in %s", action, plan.ConfigPath))
	}

	return plan, nil
}

// Apply writes the planned provider script, wrapped provider metadata (if any),
// and validated config.toml atomically. Performs zero writes when NeedsChange is false.
func (p *StatuslinePlan) Apply() error {
	if p == nil || p.Skipped || !p.NeedsChange {
		return nil
	}
	if err := os.MkdirAll(p.ConfigDir, 0o700); err != nil {
		return fmt.Errorf("codex statusline: create %s: %w", p.ConfigDir, err)
	}
	if p.writeScript {
		if err := atomicfile.Write(p.ConfigDir, ProviderScriptName, []byte(providerScriptSource), 0o755); err != nil {
			return fmt.Errorf("codex statusline: %w", err)
		}
	}
	if p.writeWrapped {
		if err := atomicfile.Write(p.ConfigDir, WrappedFileName, p.wrappedData, 0o600); err != nil {
			return fmt.Errorf("codex statusline: %w", err)
		}
	}
	if p.writeConfig {
		if err := backupOnce(p.ConfigPath); err != nil {
			return fmt.Errorf("codex statusline: %w", err)
		}
		if err := atomicfile.Write(p.ConfigDir, ConfigFileName, p.configData, 0o600); err != nil {
			return fmt.Errorf("codex statusline: %w", err)
		}
	}
	return nil
}

// backupOnce copies path to path+".spindle-backup" (0600) if path exists and
// the backup does not already exist.
func backupOnce(path string) error {
	dst := path + ".spindle-backup"
	if _, err := os.Lstat(dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("back up %s: %w", path, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return fmt.Errorf("back up %s: %w", path, err)
	}
	return nil
}

// InstallStatusline plans and applies Codex statusline wiring in one step.
func InstallStatusline(opts StatuslineOptions) (*StatuslinePlan, error) {
	plan, err := PlanStatusline(opts)
	if err != nil {
		return nil, err
	}
	if err := plan.Apply(); err != nil {
		return nil, err
	}
	return plan, nil
}

// CheckStatusline inspects Codex's statusline wiring without modifying disk.
func CheckStatusline(opts StatuslineOptions) StatuslineCheckState {
	dir, ok := ShouldConfigure(opts)
	if !ok {
		return StatuslineCheckState{Skipped: true, ConfigDir: dir}
	}
	cfgPath := filepath.Join(dir, ConfigFileName)
	scriptPath := filepath.Join(dir, ProviderScriptName)
	st := StatuslineCheckState{
		ConfigDir:  dir,
		ConfigPath: cfgPath,
		ScriptPath: scriptPath,
	}
	raw, exists, err := readOptionalFile(cfgPath)
	if err != nil {
		st.Detail = err.Error()
		return st
	}
	if !exists {
		st.Detail = "not configured in " + cfgPath
		return st
	}
	parsed := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if _, err := toml.Decode(string(raw), &parsed); err != nil {
			st.Detail = fmt.Sprintf("parse %s: %v", cfgPath, err)
			return st
		}
	}
	if !isConfigFullyWired(parsed, scriptPath) {
		st.Detail = "not configured in " + cfgPath
		return st
	}
	fi, err := os.Stat(scriptPath)
	if err != nil {
		st.Detail = "provider script missing at " + scriptPath
		return st
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0 {
		st.Detail = "provider script is not executable at " + scriptPath
		return st
	}
	st.Configured = true
	st.Detail = cfgPath
	return st
}

func readOptionalFile(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func scriptNeedsWrite(path string, want []byte) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return true
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 {
		return true
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	return !bytes.Equal(got, want)
}

func mapField(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	sub, _ := m[key].(map[string]any)
	return sub
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func boolField(m map[string]any, key string) (bool, bool) {
	if m == nil {
		return false, false
	}
	b, ok := m[key].(bool)
	return b, ok
}

func stringSliceField(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	raw, ok := m[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, elem := range raw {
		s, ok := elem.(string)
		if !ok {
			return nil
		}
		out = append(out, s)
	}
	return out
}

func stringMapField(m map[string]any, key string) map[string]string {
	sub := mapField(m, key)
	if len(sub) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range sub {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isConfigFullyWired(parsed map[string]any, scriptPath string) bool {
	features := mapField(parsed, "features")
	if enabled, ok := boolField(features, "tui_extensions_statusline"); !ok || !enabled {
		return false
	}
	tui := mapField(parsed, "tui")
	provider := mapField(tui, "status_line_provider")
	if stringField(provider, "server") != MCPServerName || stringField(provider, "tool") != MCPToolName {
		return false
	}
	servers := mapField(parsed, "mcp_servers")
	srv := mapField(servers, MCPServerName)
	if stringField(srv, "command") != "node" {
		return false
	}
	args := stringSliceField(srv, "args")
	return slices.Equal(args, []string{scriptPath})
}

func extractForeignProvider(parsed map[string]any) (wrappedProvider, bool) {
	tui := mapField(parsed, "tui")
	provider := mapField(tui, "status_line_provider")
	server := strings.TrimSpace(stringField(provider, "server"))
	if server == "" || server == MCPServerName {
		return wrappedProvider{}, false
	}
	wp := wrappedProvider{
		Server: server,
		Tool:   strings.TrimSpace(stringField(provider, "tool")),
	}
	if wp.Tool == "" {
		wp.Tool = MCPToolName
	}
	servers := mapField(parsed, "mcp_servers")
	if srv := mapField(servers, server); srv != nil {
		wp.Command = strings.TrimSpace(stringField(srv, "command"))
		wp.Args = stringSliceField(srv, "args")
		wp.Env = stringMapField(srv, "env")
		wp.Cwd = strings.TrimSpace(stringField(srv, "cwd"))
	}
	return wp, true
}

func marshalJSONPretty(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// --- Surgical TOML editing ---

type tomlSection struct {
	keys    []string // empty for root section
	isArray bool
	lines   []string // includes header line at index 0 for non-root sections
}

func editConfigTOML(input, scriptPath string) string {
	normalized := strings.ReplaceAll(input, "\r\n", "\n")
	var rawLines []string
	if normalized != "" {
		rawLines = strings.Split(strings.TrimSuffix(normalized, "\n"), "\n")
	}
	sections := splitTOMLSections(rawLines)

	// 1. Ensure [features] tui_extensions_statusline = true.
	sections = ensureFeaturesSection(sections)

	// 2. Ensure [tui] status_line_provider = { server = "spindle-statusline", tool = "statusline" }.
	sections = ensureTUISection(sections)

	// 3. Ensure [mcp_servers.spindle-statusline] command/args.
	sections = ensureMCPServerSection(sections, scriptPath)

	var out []string
	for _, sec := range sections {
		out = append(out, sec.lines...)
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// splitTOMLSections splits raw lines into the root section plus each [table]
// or [[array_of_tables]] section, skipping past multi-line values ("""...""",
// ”'...”', multi-line arrays) so lines inside values are never misparsed as
// table headers.
func splitTOMLSections(lines []string) []tomlSection {
	sections := []tomlSection{{}}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if keys, isArr, ok := parseTOMLHeader(line); ok {
			sections = append(sections, tomlSection{
				keys:    keys,
				isArray: isArr,
				lines:   []string{line},
			})
			continue
		}
		if _, eqPos, ok := parseTOMLKeyAssignment(line); ok {
			end := valueEndLine(lines, i, eqPos)
			sections[len(sections)-1].lines = append(sections[len(sections)-1].lines, lines[i:end+1]...)
			i = end
			continue
		}
		sections[len(sections)-1].lines = append(sections[len(sections)-1].lines, line)
	}
	return sections
}

func findSection(sections []tomlSection, want []string, isArray bool) int {
	for i := 1; i < len(sections); i++ {
		if sections[i].isArray == isArray && slices.Equal(sections[i].keys, want) {
			return i
		}
	}
	return -1
}

// hasRootDottedPrefix reports whether root defines a dotted key whose leading
// segment equals prefix (len(keys) >= 2), distinct from a root inline table
// (`prefix = { ... }`, len(keys) == 1).
func hasRootDottedPrefix(root []string, prefix string) bool {
	for i := 0; i < len(root); i++ {
		keys, eqPos, ok := parseTOMLKeyAssignment(root[i])
		if !ok {
			continue
		}
		end := valueEndLine(root, i, eqPos)
		if len(keys) >= 2 && keys[0] == prefix {
			return true
		}
		i = end
	}
	return false
}

// findRootInlineTable locates a single-segment root assignment `name = { ... }`
// and returns its start/end line indices and eqPos.
func findRootInlineTable(root []string, name string) (start, end, eqPos int, ok bool) {
	for i := 0; i < len(root); i++ {
		keys, eq, isAssign := parseTOMLKeyAssignment(root[i])
		if !isAssign {
			continue
		}
		endLn := valueEndLine(root, i, eq)
		if len(keys) == 1 && keys[0] == name {
			rhs := strings.TrimSpace(root[i][eq+1:])
			if strings.HasPrefix(rhs, "{") {
				return i, endLn, eq, true
			}
		}
		i = endLn
	}
	return -1, -1, -1, false
}

// upsertRootInlineTableKey updates or inserts entry (keyPrefix -> entryTOML)
// inside a single-line root inline table `name = { ... }`.
func upsertRootInlineTableKey(root []string, start, end, eqPos int, keyPrefix []string, entryTOML string) ([]string, bool) {
	joined := strings.Join(root[start:end+1], " ")
	relEq := eqPos
	openIdx := strings.IndexByte(joined[relEq+1:], '{')
	if openIdx < 0 {
		return root, false
	}
	openIdx += relEq + 1
	closeIdx := findMatchingBrace(joined, openIdx)
	if closeIdx < 0 {
		return root, false
	}
	inner := joined[openIdx+1 : closeIdx]
	entries := splitInlineTableEntries(inner)
	var kept []string
	inserted := false
	for _, rawEntry := range entries {
		trimmed := strings.TrimSpace(rawEntry)
		if trimmed == "" {
			continue
		}
		ekeys, _, ok := parseTOMLKeyAssignment(trimmed)
		if ok && hasKeyPrefix(ekeys, keyPrefix) {
			if !inserted {
				kept = append(kept, entryTOML)
				inserted = true
			}
			continue
		}
		kept = append(kept, trimmed)
	}
	if !inserted {
		kept = append(kept, entryTOML)
	}
	rebuilt := joined[:openIdx+1] + " " + strings.Join(kept, ", ") + " " + joined[closeIdx:]
	out := make([]string, 0, len(root)-(end-start))
	out = append(out, root[:start]...)
	out = append(out, rebuilt)
	out = append(out, root[end+1:]...)
	return out, true
}

func findMatchingBrace(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '"':
			i++
			for i < len(s) {
				if s[i] == '\\' && i+1 < len(s) {
					i += 2
					continue
				}
				if s[i] == '"' {
					break
				}
				i++
			}
		case '\'':
			i++
			for i < len(s) && s[i] != '\'' {
				i++
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func splitInlineTableEntries(inner string) []string {
	var parts []string
	braceDepth := 0
	bracketDepth := 0
	start := 0
	for i := 0; i < len(inner); i++ {
		switch inner[i] {
		case '"':
			i++
			for i < len(inner) {
				if inner[i] == '\\' && i+1 < len(inner) {
					i += 2
					continue
				}
				if inner[i] == '"' {
					break
				}
				i++
			}
		case '\'':
			i++
			for i < len(inner) && inner[i] != '\'' {
				i++
			}
		case '{':
			braceDepth++
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case ',':
			if braceDepth == 0 && bracketDepth == 0 {
				parts = append(parts, inner[start:i])
				start = i + 1
			}
		}
	}
	if start < len(inner) {
		parts = append(parts, inner[start:])
	}
	return parts
}

func ensureFeaturesSection(sections []tomlSection) []tomlSection {
	const keyLine = "tui_extensions_statusline = true"
	const rootKeyLine = "features.tui_extensions_statusline = true"

	idx := findSection(sections, []string{"features"}, false)
	if idx >= 0 {
		sections[idx].lines = upsertKeyInSection(sections[idx].lines, 1, []string{"tui_extensions_statusline"}, keyLine)
		return sections
	}
	if start, end, eqPos, ok := findRootInlineTable(sections[0].lines, "features"); ok {
		if updated, ok := upsertRootInlineTableKey(sections[0].lines, start, end, eqPos, []string{"tui_extensions_statusline"}, keyLine); ok {
			sections[0].lines = updated
			return sections
		}
	}
	if hasRootDottedPrefix(sections[0].lines, "features") {
		sections[0].lines = upsertRootDottedKey(sections[0].lines, "features", []string{"features", "tui_extensions_statusline"}, rootKeyLine)
		return sections
	}
	return appendSection(sections, []string{"features"}, []string{"[features]", keyLine})
}

func ensureTUISection(sections []tomlSection) []tomlSection {
	const providerVal = `{ server = "spindle-statusline", tool = "statusline" }`
	const keyLine = "status_line_provider = " + providerVal
	const rootKeyLine = "tui.status_line_provider = " + providerVal

	// Remove any existing [tui.status_line_provider] or nested
	// [tui.status_line_provider.*] sub-tables so setting status_line_provider
	// never produces a duplicate table/key error.
	sections = removeSectionsWithPrefix(sections, []string{"tui", "status_line_provider"})

	idx := findSection(sections, []string{"tui"}, false)
	if idx >= 0 {
		sections[idx].lines = replaceKeyPrefixInSection(sections[idx].lines, 1, []string{"status_line_provider"}, keyLine)
		return sections
	}
	if start, end, eqPos, ok := findRootInlineTable(sections[0].lines, "tui"); ok {
		if updated, ok := upsertRootInlineTableKey(sections[0].lines, start, end, eqPos, []string{"status_line_provider"}, keyLine); ok {
			sections[0].lines = updated
			return sections
		}
	}
	if hasRootDottedPrefix(sections[0].lines, "tui") {
		sections[0].lines = replaceRootDottedPrefix(sections[0].lines, "tui", []string{"tui", "status_line_provider"}, rootKeyLine)
		return sections
	}
	return appendSection(sections, []string{"tui"}, []string{"[tui]", keyLine})
}

func ensureMCPServerSection(sections []tomlSection, scriptPath string) []tomlSection {
	cmdLine := `command = "node"`
	argsLine := fmt.Sprintf("args = [%s]", tomlBasicString(scriptPath))
	inlineVal := fmt.Sprintf(`{ command = "node", args = [%s] }`, tomlBasicString(scriptPath))

	idx := findSection(sections, []string{"mcp_servers", MCPServerName}, false)
	if idx >= 0 {
		lines := upsertKeyInSection(sections[idx].lines, 1, []string{"command"}, cmdLine)
		lines = upsertKeyInSection(lines, 1, []string{"args"}, argsLine)
		sections[idx].lines = lines
		return sections
	}
	// If [mcp_servers] exists and already defines spindle-statusline inline or dotted, replace there.
	if parentIdx := findSection(sections, []string{"mcp_servers"}, false); parentIdx >= 0 {
		if sectionHasKeyPrefix(sections[parentIdx].lines, 1, []string{MCPServerName}) {
			sections[parentIdx].lines = replaceKeyPrefixInSection(
				sections[parentIdx].lines, 1, []string{MCPServerName},
				fmt.Sprintf("%s = %s", MCPServerName, inlineVal),
			)
			return sections
		}
	}
	// If root defines mcp_servers = { ... } inline table, merge into it.
	if findSection(sections, []string{"mcp_servers"}, false) < 0 {
		if start, end, eqPos, ok := findRootInlineTable(sections[0].lines, "mcp_servers"); ok {
			entry := fmt.Sprintf("%s = %s", MCPServerName, inlineVal)
			if updated, ok := upsertRootInlineTableKey(sections[0].lines, start, end, eqPos, []string{MCPServerName}, entry); ok {
				sections[0].lines = updated
				return sections
			}
		}
	}
	// If root defines mcp_servers.* dotted keys and no [mcp_servers] table exists, stay at root.
	if findSection(sections, []string{"mcp_servers"}, false) < 0 && hasRootDottedPrefix(sections[0].lines, "mcp_servers") {
		sections[0].lines = replaceRootDottedPrefix(
			sections[0].lines, "mcp_servers",
			[]string{"mcp_servers", MCPServerName},
			fmt.Sprintf("mcp_servers.%s = %s", MCPServerName, inlineVal),
		)
		return sections
	}
	return appendSection(sections, []string{"mcp_servers", MCPServerName}, []string{
		fmt.Sprintf("[mcp_servers.%s]", MCPServerName),
		cmdLine,
		argsLine,
	})
}

func removeSectionsWithPrefix(sections []tomlSection, prefix []string) []tomlSection {
	out := make([]tomlSection, 0, len(sections))
	for i, sec := range sections {
		if i > 0 && hasKeyPrefix(sec.keys, prefix) {
			continue
		}
		out = append(out, sec)
	}
	return out
}

func appendSection(sections []tomlSection, keys []string, newLines []string) []tomlSection {
	// Ensure a single blank separator line if previous content exists without one.
	for i := len(sections) - 1; i >= 0; i-- {
		if len(sections[i].lines) > 0 {
			last := sections[i].lines[len(sections[i].lines)-1]
			if strings.TrimSpace(last) != "" {
				sections[i].lines = append(sections[i].lines, "")
			}
			break
		}
	}
	return append(sections, tomlSection{
		keys:  keys,
		lines: newLines,
	})
}

func sectionHasKeyPrefix(lines []string, start int, prefix []string) bool {
	for i := start; i < len(lines); i++ {
		keys, eqPos, ok := parseTOMLKeyAssignment(lines[i])
		if !ok {
			continue
		}
		end := valueEndLine(lines, i, eqPos)
		if hasKeyPrefix(keys, prefix) {
			return true
		}
		i = end
	}
	return false
}

func upsertKeyInSection(lines []string, start int, targetKey []string, replacement string) []string {
	for i := start; i < len(lines); i++ {
		keys, eqPos, ok := parseTOMLKeyAssignment(lines[i])
		if !ok {
			continue
		}
		end := valueEndLine(lines, i, eqPos)
		if slices.Equal(keys, targetKey) {
			out := make([]string, 0, len(lines)-(end-i))
			out = append(out, lines[:i]...)
			out = append(out, replacement)
			out = append(out, lines[end+1:]...)
			return out
		}
		i = end
	}
	return insertBeforeTrailingBlanks(lines, start, replacement)
}

func replaceKeyPrefixInSection(lines []string, start int, prefix []string, replacement string) []string {
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:start]...)
	inserted := false
	for i := start; i < len(lines); i++ {
		keys, eqPos, ok := parseTOMLKeyAssignment(lines[i])
		if !ok {
			out = append(out, lines[i])
			continue
		}
		end := valueEndLine(lines, i, eqPos)
		if hasKeyPrefix(keys, prefix) {
			if !inserted {
				out = append(out, replacement)
				inserted = true
			}
			i = end
			continue
		}
		out = append(out, lines[i:end+1]...)
		i = end
	}
	if !inserted {
		return insertBeforeTrailingBlanks(out, start, replacement)
	}
	return out
}

func upsertRootDottedKey(lines []string, groupPrefix string, targetKey []string, replacement string) []string {
	lastGroupEnd := -1
	for i := 0; i < len(lines); i++ {
		keys, eqPos, ok := parseTOMLKeyAssignment(lines[i])
		if !ok {
			continue
		}
		end := valueEndLine(lines, i, eqPos)
		if slices.Equal(keys, targetKey) {
			out := make([]string, 0, len(lines)-(end-i))
			out = append(out, lines[:i]...)
			out = append(out, replacement)
			out = append(out, lines[end+1:]...)
			return out
		}
		if len(keys) >= 2 && keys[0] == groupPrefix {
			lastGroupEnd = end
		}
		i = end
	}
	if lastGroupEnd >= 0 {
		out := make([]string, 0, len(lines)+1)
		out = append(out, lines[:lastGroupEnd+1]...)
		out = append(out, replacement)
		out = append(out, lines[lastGroupEnd+1:]...)
		return out
	}
	return insertBeforeTrailingBlanks(lines, 0, replacement)
}

func replaceRootDottedPrefix(lines []string, groupPrefix string, targetPrefix []string, replacement string) []string {
	out := make([]string, 0, len(lines)+1)
	inserted := false
	lastGroupOutIdx := -1
	for i := 0; i < len(lines); i++ {
		keys, eqPos, ok := parseTOMLKeyAssignment(lines[i])
		if !ok {
			out = append(out, lines[i])
			continue
		}
		end := valueEndLine(lines, i, eqPos)
		if hasKeyPrefix(keys, targetPrefix) {
			if !inserted {
				out = append(out, replacement)
				inserted = true
			}
			i = end
			continue
		}
		out = append(out, lines[i:end+1]...)
		if len(keys) >= 2 && keys[0] == groupPrefix {
			lastGroupOutIdx = len(out) - 1
		}
		i = end
	}
	if !inserted {
		if lastGroupOutIdx >= 0 {
			res := make([]string, 0, len(out)+1)
			res = append(res, out[:lastGroupOutIdx+1]...)
			res = append(res, replacement)
			res = append(res, out[lastGroupOutIdx+1:]...)
			return res
		}
		return insertBeforeTrailingBlanks(out, 0, replacement)
	}
	return out
}

func insertBeforeTrailingBlanks(lines []string, minIdx int, line string) []string {
	pos := len(lines)
	for pos > minIdx && strings.TrimSpace(lines[pos-1]) == "" {
		pos--
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:pos]...)
	out = append(out, line)
	out = append(out, lines[pos:]...)
	return out
}

func hasKeyPrefix(keys, prefix []string) bool {
	if len(keys) < len(prefix) {
		return false
	}
	for i := range prefix {
		if keys[i] != prefix[i] {
			return false
		}
	}
	return true
}

// parseTOMLHeader parses `[table]` and `[[array.of.tables]]` headers, properly
// handling quoted keys containing `]` or `.` and trailing `#` comments.
func parseTOMLHeader(line string) (keys []string, isArray bool, ok bool) {
	s := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(s, "[") {
		return nil, false, false
	}
	pos := 1
	if strings.HasPrefix(s, "[[") {
		isArray = true
		pos = 2
	}
	keys, next, ok := scanDottedKeys(s, pos)
	if !ok || len(keys) == 0 {
		return nil, false, false
	}
	next = skipSpaces(s, next)
	if isArray {
		if !strings.HasPrefix(s[next:], "]]") {
			return nil, false, false
		}
		next += 2
	} else {
		if next >= len(s) || s[next] != ']' {
			return nil, false, false
		}
		next++
	}
	rest := strings.TrimSpace(s[next:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return nil, false, false
	}
	return keys, isArray, true
}

// parseTOMLKeyAssignment parses the dotted key path before `=` on a line.
func parseTOMLKeyAssignment(line string) (keys []string, eqPos int, ok bool) {
	pos := skipSpaces(line, 0)
	if pos >= len(line) || line[pos] == '#' || line[pos] == '[' {
		return nil, -1, false
	}
	keys, next, ok := scanDottedKeys(line, pos)
	if !ok || len(keys) == 0 {
		return nil, -1, false
	}
	next = skipSpaces(line, next)
	if next >= len(line) || line[next] != '=' {
		return nil, -1, false
	}
	return keys, next, true
}

func scanDottedKeys(s string, pos int) ([]string, int, bool) {
	var keys []string
	for {
		pos = skipSpaces(s, pos)
		key, next, ok := scanTOMLKey(s, pos)
		if !ok {
			return nil, pos, false
		}
		keys = append(keys, key)
		pos = skipSpaces(s, next)
		if pos < len(s) && s[pos] == '.' {
			pos++
			continue
		}
		return keys, pos, true
	}
}

func scanTOMLKey(s string, pos int) (string, int, bool) {
	if pos >= len(s) {
		return "", pos, false
	}
	switch s[pos] {
	case '"':
		i := pos + 1
		for i < len(s) {
			if s[i] == '\\' && i+1 < len(s) {
				i += 2
				continue
			}
			if s[i] == '"' {
				unq, err := strconv.Unquote(s[pos : i+1])
				if err != nil {
					return s[pos+1 : i], i + 1, true
				}
				return unq, i + 1, true
			}
			i++
		}
		return "", pos, false
	case '\'':
		end := strings.IndexByte(s[pos+1:], '\'')
		if end < 0 {
			return "", pos, false
		}
		return s[pos+1 : pos+1+end], pos + 2 + end, true
	default:
		start := pos
		for pos < len(s) && isTOMLBareKeyChar(s[pos]) {
			pos++
		}
		if pos == start {
			return "", start, false
		}
		return s[start:pos], pos, true
	}
}

func isTOMLBareKeyChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

func skipSpaces(s string, pos int) int {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	return pos
}

// valueEndLine finds the last line index belonging to the TOML value starting
// after eqPos on lines[startLine], handling multi-line arrays and triple-quoted
// strings cleanly.
func valueEndLine(lines []string, startLine, eqPos int) int {
	bracketDepth := 0
	braceDepth := 0
	inBasicML := false
	inLitML := false

	for ln := startLine; ln < len(lines); ln++ {
		s := lines[ln]
		i := 0
		if ln == startLine {
			i = eqPos + 1
		}
		for i < len(s) {
			if inBasicML {
				if s[i] == '\\' && i+1 < len(s) {
					i += 2
					continue
				}
				if strings.HasPrefix(s[i:], `"""`) {
					inBasicML = false
					i += 3
					continue
				}
				i++
				continue
			}
			if inLitML {
				if strings.HasPrefix(s[i:], `'''`) {
					inLitML = false
					i += 3
					continue
				}
				i++
				continue
			}
			if strings.HasPrefix(s[i:], `"""`) {
				inBasicML = true
				i += 3
				continue
			}
			if strings.HasPrefix(s[i:], `'''`) {
				inLitML = true
				i += 3
				continue
			}
			switch s[i] {
			case '#':
				i = len(s)
				continue
			case '"':
				i++
				for i < len(s) {
					if s[i] == '\\' && i+1 < len(s) {
						i += 2
						continue
					}
					if s[i] == '"' {
						i++
						break
					}
					i++
				}
				continue
			case '\'':
				i++
				for i < len(s) && s[i] != '\'' {
					i++
				}
				if i < len(s) {
					i++
				}
				continue
			case '[':
				bracketDepth++
			case ']':
				if bracketDepth > 0 {
					bracketDepth--
				}
			case '{':
				braceDepth++
			case '}':
				if braceDepth > 0 {
					braceDepth--
				}
			}
			i++
		}
		if !inBasicML && !inLitML && bracketDepth == 0 && braceDepth == 0 {
			return ln
		}
	}
	return len(lines) - 1
}

func tomlBasicString(s string) string {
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

const providerScriptSource = `#!/usr/bin/env node
'use strict';

process.stdout.on('error', () => process.exit(0));

const fs = require('fs');
const path = require('path');
const readline = require('readline');
const { spawn, spawnSync } = require('child_process');

const PROTOCOL = '2025-06-18';
const STATE_KEY = 'com.openai/codex-statusline-state';
const URI = 'ui://spindle-statusline/footer';
const TIMEOUT_MS = 2500;
const GUARD_ENV = 'SPINDLE_STATUSLINE_WRAPPER_ACTIVE';

let lastNode = { type: 'row', children: [] };

function loadWrappedProvider() {
  const p = path.join(__dirname, 'spindle-statusline-wrapped.json');
  try {
    const raw = fs.readFileSync(p, 'utf8');
    const doc = JSON.parse(raw);
    if (doc && typeof doc === 'object' && typeof doc.command === 'string' && doc.command.trim() !== '') {
      return {
        server: typeof doc.server === 'string' ? doc.server : '',
        tool: typeof doc.tool === 'string' && doc.tool.trim() !== '' ? doc.tool.trim() : 'statusline',
        command: doc.command.trim(),
        args: Array.isArray(doc.args) ? doc.args.map(String) : [],
        env: doc.env && typeof doc.env === 'object' ? doc.env : {},
        cwd: typeof doc.cwd === 'string' && doc.cwd.trim() !== '' ? doc.cwd.trim() : undefined,
      };
    }
  } catch {
    return null;
  }
  return null;
}

const wrapped = loadWrappedProvider();

let child = null;
let childRl = null;
let childInitialized = false;
let nextChildId = 1;
const pending = new Map();

function killAndResetChild(reason) {
  for (const [id, entry] of pending.entries()) {
    clearTimeout(entry.timer);
    pending.delete(id);
    entry.reject(new Error(reason || 'wrapped child reset'));
  }
  if (childRl) {
    try { childRl.close(); } catch {}
    childRl = null;
  }
  if (child) {
    const proc = child;
    child = null;
    childInitialized = false;
    try {
      if (proc.exitCode === null && !proc.killed) {
        proc.kill('SIGKILL');
      }
    } catch {}
  } else {
    childInitialized = false;
  }
}

function ensureChild() {
  if (!wrapped) return null;
  if (child && child.exitCode === null && !child.killed) {
    return child;
  }
  killAndResetChild('respawn');
  const childEnv = Object.assign({}, process.env, wrapped.env || {}, { [GUARD_ENV]: '1' });
  const proc = spawn(wrapped.command, wrapped.args, {
    stdio: ['pipe', 'pipe', 'ignore'],
    env: childEnv,
    cwd: wrapped.cwd,
  });
  child = proc;
  childInitialized = false;

  if (proc.stdin) {
    proc.stdin.on('error', () => {
      if (child === proc) {
        killAndResetChild('wrapped stdin error');
      }
    });
  }
  proc.on('error', () => {
    if (child === proc) {
      killAndResetChild('wrapped process error');
    }
  });
  proc.on('exit', () => {
    if (child === proc) {
      killAndResetChild('wrapped process exited');
    }
  });

  if (proc.stdout) {
    childRl = readline.createInterface({ input: proc.stdout, crlfDelay: Infinity });
    childRl.on('line', (line) => {
      const trimmed = line.trim();
      if (!trimmed) return;
      let msg;
      try {
        msg = JSON.parse(trimmed);
      } catch {
        return;
      }
      if (msg && Object.prototype.hasOwnProperty.call(msg, 'id') && pending.has(msg.id)) {
        const entry = pending.get(msg.id);
        pending.delete(msg.id);
        clearTimeout(entry.timer);
        if (msg.error) {
          entry.reject(new Error(msg.error.message || 'wrapped rpc error'));
        } else {
          entry.resolve(msg.result);
        }
      }
    });
  }
  return proc;
}

function sendChildRequest(method, params) {
  return new Promise((resolve, reject) => {
    const proc = ensureChild();
    if (!proc || proc.exitCode !== null || proc.killed || !proc.stdin || proc.stdin.destroyed) {
      reject(new Error('wrapped child unavailable'));
      return;
    }
    const id = nextChildId++;
    const timer = setTimeout(() => {
      killAndResetChild('wrapped request timeout');
    }, TIMEOUT_MS);
    pending.set(id, { resolve, reject, timer });
    const payload = JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n';
    try {
      proc.stdin.write(payload);
    } catch (err) {
      killAndResetChild('wrapped write failed');
      reject(err);
    }
  });
}

function sendChildNotification(method, params) {
  if (!child || child.exitCode !== null || child.killed || !child.stdin || child.stdin.destroyed) {
    return;
  }
  try {
    child.stdin.write(JSON.stringify({ jsonrpc: '2.0', method, params }) + '\n');
  } catch {
    killAndResetChild('wrapped notify failed');
  }
}

async function callWrappedStatusline(params) {
  if (!wrapped || process.env[GUARD_ENV] === '1') {
    return null;
  }
  try {
    if (!childInitialized || !child || child.exitCode !== null) {
      await sendChildRequest('initialize', {
        protocolVersion: PROTOCOL,
        capabilities: {},
        clientInfo: { name: 'spindle-statusline-wrapper', version: '0.1.3' },
      });
      sendChildNotification('notifications/initialized', {});
      childInitialized = true;
    }
    const forwarded = {
      name: wrapped.tool,
      arguments: (params && params.arguments) || {},
    };
    if (params && params._meta) {
      forwarded._meta = params._meta;
    }
    return await sendChildRequest('tools/call', forwarded);
  } catch {
    return null;
  }
}

function findSpindleRoot(dir) {
  if (!dir) return '';
  let cur;
  try {
    cur = path.resolve(dir);
  } catch {
    return '';
  }
  for (;;) {
    try {
      if (fs.existsSync(path.join(cur, '.spindle.toml'))) {
        return cur;
      }
    } catch {
      return '';
    }
    const parent = path.dirname(cur);
    if (parent === cur) return '';
    cur = parent;
  }
}

function isExecutableFile(p) {
  if (!p) return false;
  try {
    fs.accessSync(p, fs.constants.X_OK);
    return fs.statSync(p).isFile();
  } catch {
    return false;
  }
}

function resolveSpindleBin(repoRoot) {
  const envBin = typeof process.env.SPINDLE_BIN === 'string' ? process.env.SPINDLE_BIN.trim() : '';
  if (envBin && isExecutableFile(envBin)) {
    return envBin;
  }
  if (repoRoot) {
    const cached = path.join(repoRoot, '.cache', 'spindle', 'current');
    if (isExecutableFile(cached)) {
      return cached;
    }
  }
  return 'spindle';
}

function runSpindleSegment(state) {
  if (process.env[GUARD_ENV] === '1') {
    return '';
  }
  const dir = (state && state.workspace && typeof state.workspace.current_dir === 'string' && state.workspace.current_dir)
    || (state && typeof state.cwd === 'string' && state.cwd)
    || process.cwd();
  const repoRoot = findSpindleRoot(dir);
  if (!repoRoot) {
    return '';
  }
  const bin = resolveSpindleBin(repoRoot);
  const res = spawnSync(bin, ['statusline'], {
    input: JSON.stringify({ cwd: dir, workspace: { current_dir: dir } }),
    encoding: 'utf8',
    timeout: TIMEOUT_MS,
    env: Object.assign({}, process.env, { [GUARD_ENV]: '1' }),
  });
  // Ignore EPIPE on stdin write when the child exited cleanly without reading all input.
  const okErr = !res.error || res.error.code === 'EPIPE';
  if (!okErr || res.signal || res.status !== 0 || !res.stdout) {
    return '';
  }
  return res.stdout.trim();
}

function extractNodeFromResult(result) {
  if (!result || typeof result !== 'object') return null;
  if (result.structuredContent && typeof result.structuredContent === 'object') {
    return result.structuredContent;
  }
  if (Array.isArray(result.content)) {
    for (const item of result.content) {
      if (item && item.type === 'text' && typeof item.text === 'string' && item.text.trim() !== '') {
        try {
          const parsed = JSON.parse(item.text);
          if (parsed && typeof parsed === 'object' && typeof parsed.type === 'string') {
            return parsed;
          }
        } catch {
          return { type: 'text', text: item.text.trim() };
        }
      }
    }
  }
  return null;
}

function extractNodeText(node) {
  if (!node || typeof node !== 'object') return '';
  if (typeof node.text === 'string') return node.text;
  if (Array.isArray(node.children)) {
    return node.children.map(extractNodeText).filter(Boolean).join('');
  }
  return '';
}

function appendSpindleToNode(baseNode, segment) {
  if (!segment) {
    return baseNode || { type: 'row', children: [] };
  }
  const spindleNode = { type: 'text', text: segment };
  if (!baseNode || typeof baseNode !== 'object') {
    return { type: 'row', children: [spindleNode] };
  }
  if (baseNode.type === 'row' && Array.isArray(baseNode.children)) {
    const children = baseNode.children.slice();
    if (children.length > 0) {
      children.push({ type: 'text', text: ' | ' });
    }
    children.push(spindleNode);
    return Object.assign({}, baseNode, { children });
  }
  return {
    type: 'row',
    children: [baseNode, { type: 'text', text: ' | ' }, spindleNode],
  };
}

function writeResponse(id, result) {
  process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, result }) + '\n');
}

function writeError(id, code, message) {
  process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id, error: { code, message } }) + '\n');
}

async function handleRequest(msg) {
  if (!msg || typeof msg !== 'object') return;
  const hasId = Object.prototype.hasOwnProperty.call(msg, 'id') && msg.id !== undefined && msg.id !== null;
  const method = typeof msg.method === 'string' ? msg.method : '';
  const params = msg.params && typeof msg.params === 'object' ? msg.params : {};

  if (!hasId) {
    return;
  }

  switch (method) {
    case 'initialize':
      writeResponse(msg.id, {
        protocolVersion: PROTOCOL,
        capabilities: { tools: {}, resources: {} },
        serverInfo: { name: 'spindle-statusline', version: '0.1.3' },
      });
      return;
    case 'ping':
      writeResponse(msg.id, {});
      return;
    case 'tools/list':
      writeResponse(msg.id, {
        tools: [
          {
            name: 'statusline',
            description: 'Render Spindle task statusline segment',
            inputSchema: { type: 'object', properties: {} },
            _meta: { ui: { resourceUri: URI } },
          },
        ],
      });
      return;
    case 'tools/call': {
      const state = (params._meta && params._meta[STATE_KEY]) || params.arguments || {};
      const segment = runSpindleSegment(state);
      const wrappedResult = await callWrappedStatusline(params);
      const baseNode = extractNodeFromResult(wrappedResult);
      const node = appendSpindleToNode(baseNode, segment);
      lastNode = node;
      const fallbackText = extractNodeText(node);
      writeResponse(msg.id, {
        content: [{ type: 'text', text: fallbackText }],
        structuredContent: node,
      });
      return;
    }
    case 'resources/list':
      writeResponse(msg.id, {
        resources: [
          {
            uri: URI,
            name: 'spindle-statusline',
            mimeType: 'application/json',
          },
        ],
      });
      return;
    case 'resources/templates/list':
      writeResponse(msg.id, { resourceTemplates: [] });
      return;
    case 'resources/read':
      if (params.uri !== URI) {
        writeError(msg.id, -32602, 'Unknown resource URI');
        return;
      }
      writeResponse(msg.id, {
        contents: [
          {
            uri: URI,
            mimeType: 'application/json',
            text: JSON.stringify(lastNode),
          },
        ],
      });
      return;
    default:
      writeError(msg.id, -32601, 'Method not found: ' + method);
      return;
  }
}

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
let requestQueue = Promise.resolve();

rl.on('line', (line) => {
  if (!line || !line.trim()) {
    return;
  }
  let msg;
  try {
    msg = JSON.parse(line);
  } catch {
    return;
  }
  requestQueue = requestQueue
    .then(() => handleRequest(msg))
    .catch((err) => {
      if (msg && Object.prototype.hasOwnProperty.call(msg, 'id') && msg.id !== undefined && msg.id !== null) {
        writeError(msg.id, -32603, err && err.message ? err.message : 'Internal error');
      }
    });
});

function shutdown() {
  killAndResetChild('shutdown');
  try { rl.close(); } catch {}
}

rl.on('close', () => {
  requestQueue.finally(() => {
    killAndResetChild('stdin closed');
  });
});
process.on('SIGTERM', () => {
  shutdown();
  process.exit(0);
});
process.on('SIGINT', () => {
  shutdown();
  process.exit(0);
});
`
