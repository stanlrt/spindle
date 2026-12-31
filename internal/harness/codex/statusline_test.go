package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func noLookPath(string) (string, error) { return "", exec.ErrNotFound }
func hasCodexPath(name string) (string, error) {
	if name == CLI {
		return "/usr/local/bin/codex", nil
	}
	return "", exec.ErrNotFound
}

func TestConfigDirRespectsCodexHome(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom-codex")
	got := ConfigDir(func(k string) string {
		if k == CodexHomeEnv {
			return custom
		}
		return ""
	}, "/ignored")
	if got != custom {
		t.Fatalf("ConfigDir = %q, want %q", got, custom)
	}
	fb := ConfigDir(func(string) string { return "" }, "/home/tester")
	if want := filepath.Join("/home/tester", ".codex"); fb != want {
		t.Fatalf("fallback ConfigDir = %q, want %q", fb, want)
	}
}

func TestCodexStatuslineFastSkipsWhenAbsent(t *testing.T) {
	home := t.TempDir()
	plan, err := InstallStatusline(StatuslineOptions{
		Getenv:   func(string) string { return "" },
		Home:     home,
		LookPath: noLookPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Skipped || plan.NeedsChange {
		t.Fatalf("expected skipped no-op, got %+v", plan)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected .codex not created, stat err = %v", err)
	}
	if st := CheckStatusline(StatuslineOptions{Home: home, LookPath: noLookPath}); !st.Skipped {
		t.Fatalf("expected CheckStatusline skipped, got %+v", st)
	}
}

func TestCodexStatuslineFreshInstallAndIdempotentNoop(t *testing.T) {
	codexHome := filepath.Join(t.TempDir(), "codex")
	opts := StatuslineOptions{
		Getenv: func(k string) string {
			if k == CodexHomeEnv {
				return codexHome
			}
			return ""
		},
		LookPath: hasCodexPath,
	}

	plan, err := InstallStatusline(opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Skipped || !plan.NeedsChange {
		t.Fatalf("expected fresh install changes, got %+v", plan)
	}

	scriptPath := filepath.Join(codexHome, ProviderScriptName)
	cfgPath := filepath.Join(codexHome, ConfigFileName)

	sfi, err := os.Stat(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && sfi.Mode().Perm() != 0o755 {
		t.Fatalf("provider script mode = %o, want 0755", sfi.Mode().Perm())
	}
	cfi, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && cfi.Mode().Perm() != 0o600 {
		t.Fatalf("config.toml mode = %o, want 0600", cfi.Mode().Perm())
	}

	// Verify TOML decodes cleanly and has all required settings.
	raw, _ := os.ReadFile(cfgPath)
	parsed := map[string]any{}
	if _, err := toml.Decode(string(raw), &parsed); err != nil {
		t.Fatalf("config.toml invalid TOML: %v\n%s", err, raw)
	}
	if !isConfigFullyWired(parsed, scriptPath) {
		t.Fatalf("config.toml not fully wired:\n%s", raw)
	}

	// Zero-write no-op on 2nd run.
	past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	_ = os.Chtimes(cfgPath, past, past)
	_ = os.Chtimes(scriptPath, past, past)

	plan2, err := InstallStatusline(opts)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.NeedsChange {
		t.Fatalf("2nd run expected NeedsChange=false, got %+v", plan2)
	}
	cfi2, _ := os.Stat(cfgPath)
	sfi2, _ := os.Stat(scriptPath)
	if !cfi2.ModTime().Equal(past) || !sfi2.ModTime().Equal(past) {
		t.Fatalf("2nd run rewrote files: cfg=%v script=%v want=%v", cfi2.ModTime(), sfi2.ModTime(), past)
	}

	st := CheckStatusline(opts)
	if st.Skipped || !st.Configured {
		t.Fatalf("CheckStatusline = %+v, want Configured=true", st)
	}
}

func TestCodexStatuslineSurgicalTOMLEdgeCases(t *testing.T) {
	t.Run("array of tables never swallowed into tui", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, ConfigFileName)
		initial := `# User Codex config
[tui]
# Keep my theme comment
theme = "dark"

[[skills.config]]
name = "alpha"
enabled = true

[[skills.config]]
name = "beta"
enabled = false

[mcp_servers."weird]name"]
command = "echo"
args = ["hello"]
`
		if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		opts := StatuslineOptions{
			Getenv: func(k string) string {
				if k == CodexHomeEnv {
					return dir
				}
				return ""
			},
			LookPath: noLookPath,
		}
		if _, err := InstallStatusline(opts); err != nil {
			t.Fatal(err)
		}
		// Verify one-time backup was written with the original contents.
		backupRaw, err := os.ReadFile(cfgPath + ".spindle-backup")
		if err != nil {
			t.Fatalf("expected backup file: %v", err)
		}
		if string(backupRaw) != initial {
			t.Fatalf("backup mismatch")
		}
		raw, _ := os.ReadFile(cfgPath)
		text := string(raw)
		if !strings.Contains(text, "# User Codex config") || !strings.Contains(text, "# Keep my theme comment") {
			t.Fatalf("comments were not preserved:\n%s", text)
		}
		parsed := map[string]any{}
		if _, err := toml.Decode(text, &parsed); err != nil {
			t.Fatalf("invalid TOML:\n%s\nerr: %v", text, err)
		}
		// Verify [[skills.config]] remained an array of 2 tables under skills, NOT under tui!
		tui := mapField(parsed, "tui")
		if _, leaked := tui["skills"]; leaked {
			t.Fatalf("skills leaked into [tui]: %+v\n%s", tui, text)
		}
		skills := mapField(parsed, "skills")
		arr, ok := skills["config"].([]map[string]any)
		if !ok || len(arr) != 2 {
			t.Fatalf("skills.config = %#v, want 2 array entries\n%s", skills["config"], text)
		}
		// Verify quoted table header containing `]` survived untouched.
		servers := mapField(parsed, "mcp_servers")
		if weird := mapField(servers, "weird]name"); stringField(weird, "command") != "echo" {
			t.Fatalf("quoted table header damaged: %+v\n%s", servers, text)
		}
	})

	t.Run("existing tui.status_line_provider subtable is wrapped and replaced", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, ConfigFileName)
		initial := `[features]
other_flag = true

[tui]
theme = "light"

[tui.status_line_provider]
server = "custom-footer"
tool = "render_footer"

[mcp_servers.custom-footer]
command = "node"
args = ["/opt/custom/footer.js", "--compact"]
`
		if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		opts := StatuslineOptions{
			Getenv: func(k string) string {
				if k == CodexHomeEnv {
					return dir
				}
				return ""
			},
			LookPath: noLookPath,
		}
		plan, err := InstallStatusline(opts)
		if err != nil {
			t.Fatal(err)
		}
		if plan.WrapServer != "custom-footer" {
			t.Fatalf("WrapServer = %q, want custom-footer", plan.WrapServer)
		}
		// Verify wrapped metadata file.
		wRaw, err := os.ReadFile(filepath.Join(dir, WrappedFileName))
		if err != nil {
			t.Fatal(err)
		}
		var wp wrappedProvider
		if err := json.Unmarshal(wRaw, &wp); err != nil {
			t.Fatal(err)
		}
		if wp.Server != "custom-footer" || wp.Tool != "render_footer" || wp.Command != "node" || len(wp.Args) != 2 {
			t.Fatalf("wrappedProvider = %+v", wp)
		}
		// Verify config.toml is valid and preserves other_flag and custom-footer mcp_server.
		raw, _ := os.ReadFile(cfgPath)
		parsed := map[string]any{}
		if _, err := toml.Decode(string(raw), &parsed); err != nil {
			t.Fatalf("invalid TOML: %v\n%s", err, raw)
		}
		if !isConfigFullyWired(parsed, filepath.Join(dir, ProviderScriptName)) {
			t.Fatalf("not fully wired:\n%s", raw)
		}
		if b, _ := boolField(mapField(parsed, "features"), "other_flag"); !b {
			t.Fatalf("other_flag lost:\n%s", raw)
		}
		if srv := mapField(mapField(parsed, "mcp_servers"), "custom-footer"); stringField(srv, "command") != "node" {
			t.Fatalf("custom-footer mcp_server lost:\n%s", raw)
		}
	})

	t.Run("root dotted keys preserved without duplicate table errors", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, ConfigFileName)
		initial := `features.experimental = true
tui.theme = "solarized"
tui.status_line_provider.server = "old-srv"
tui.status_line_provider.tool = "old-tool"
`
		if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		opts := StatuslineOptions{
			Getenv: func(k string) string {
				if k == CodexHomeEnv {
					return dir
				}
				return ""
			},
			LookPath: noLookPath,
		}
		if _, err := InstallStatusline(opts); err != nil {
			t.Fatalf("root dotted keys failed: %v", err)
		}
		raw, _ := os.ReadFile(cfgPath)
		parsed := map[string]any{}
		if _, err := toml.Decode(string(raw), &parsed); err != nil {
			t.Fatalf("invalid TOML: %v\n%s", err, raw)
		}
		if !isConfigFullyWired(parsed, filepath.Join(dir, ProviderScriptName)) {
			t.Fatalf("not wired:\n%s", raw)
		}
		if stringField(mapField(parsed, "tui"), "theme") != "solarized" {
			t.Fatalf("tui.theme lost:\n%s", raw)
		}
	})

	t.Run("refuses malformed TOML without writing wrapped or config", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, ConfigFileName)
		bad := "[tui\nbroken = = =\n"
		if err := os.WriteFile(cfgPath, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := InstallStatusline(StatuslineOptions{
			Getenv: func(k string) string {
				if k == CodexHomeEnv {
					return dir
				}
				return ""
			},
			LookPath: hasCodexPath,
		})
		if err == nil {
			t.Fatal("expected error for malformed TOML")
		}
		got, _ := os.ReadFile(cfgPath)
		if string(got) != bad {
			t.Fatalf("malformed config.toml was modified: %q", string(got))
		}
		if _, err := os.Stat(filepath.Join(dir, WrappedFileName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("wrapped file written despite malformed TOML")
		}
	})

	t.Run("root inline tables and nested tui.status_line_provider subtables", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, ConfigFileName)
		initial := `features = { experimental = true } # keep comment
tui = { theme = "dark" }

[tui.status_line_provider]
server = "nested-srv"
tool = "render"

[tui.status_line_provider.extra]
foo = "bar"
`
		// Note: in TOML, root `tui = { ... }` cannot coexist with `[tui.status_line_provider]`
		// in the same file, so test root inline tables and nested subtables separately below.
		_ = initial
		inlineOnly := `features = { experimental = true } # keep comment
tui = { theme = "dark", status_line_provider = { server = "old-inline", tool = "old" } }
`
		if err := os.WriteFile(cfgPath, []byte(inlineOnly), 0o600); err != nil {
			t.Fatal(err)
		}
		opts := StatuslineOptions{
			Getenv: func(k string) string {
				if k == CodexHomeEnv {
					return dir
				}
				return ""
			},
			LookPath: noLookPath,
		}
		plan, err := InstallStatusline(opts)
		if err != nil {
			t.Fatalf("root inline tables failed: %v", err)
		}
		if plan.WrapServer != "old-inline" {
			t.Fatalf("WrapServer = %q, want old-inline", plan.WrapServer)
		}
		raw, _ := os.ReadFile(cfgPath)
		parsed := map[string]any{}
		if _, err := toml.Decode(string(raw), &parsed); err != nil {
			t.Fatalf("invalid TOML:\n%s\nerr: %v", raw, err)
		}
		if !isConfigFullyWired(parsed, filepath.Join(dir, ProviderScriptName)) {
			t.Fatalf("not fully wired:\n%s", raw)
		}
		if b, _ := boolField(mapField(parsed, "features"), "experimental"); !b {
			t.Fatalf("features.experimental lost:\n%s", raw)
		}
		if stringField(mapField(parsed, "tui"), "theme") != "dark" {
			t.Fatalf("tui.theme lost:\n%s", raw)
		}

		// Nested [tui.status_line_provider.extra] sub-table cleaned up cleanly.
		dir2 := t.TempDir()
		cfgPath2 := filepath.Join(dir2, ConfigFileName)
		nested := `[tui]
theme = "dark"

[tui.status_line_provider]
server = "nested-srv"
tool = "render"

[tui.status_line_provider.extra]
foo = "bar"
`
		if err := os.WriteFile(cfgPath2, []byte(nested), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallStatusline(StatuslineOptions{
			Getenv: func(k string) string {
				if k == CodexHomeEnv {
					return dir2
				}
				return ""
			},
			LookPath: noLookPath,
		}); err != nil {
			t.Fatalf("nested subtable failed: %v", err)
		}
		raw2, _ := os.ReadFile(cfgPath2)
		parsed2 := map[string]any{}
		if _, err := toml.Decode(string(raw2), &parsed2); err != nil {
			t.Fatalf("invalid TOML after nested cleanup:\n%s\nerr: %v", raw2, err)
		}
		if !isConfigFullyWired(parsed2, filepath.Join(dir2, ProviderScriptName)) {
			t.Fatalf("not fully wired after nested cleanup:\n%s", raw2)
		}
	})

	t.Run("multiline string and array containing [tui] not misparsed as header", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, ConfigFileName)
		initial := `note = """
[tui]
fake = true
"""
items = [
  "[tui]",
  "ok",
]
`
		if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallStatusline(StatuslineOptions{
			Getenv: func(k string) string {
				if k == CodexHomeEnv {
					return dir
				}
				return ""
			},
			LookPath: noLookPath,
		}); err != nil {
			t.Fatalf("multiline value test failed: %v", err)
		}
		raw, _ := os.ReadFile(cfgPath)
		parsed := map[string]any{}
		if _, err := toml.Decode(string(raw), &parsed); err != nil {
			t.Fatalf("invalid TOML:\n%s\nerr: %v", raw, err)
		}
		if !isConfigFullyWired(parsed, filepath.Join(dir, ProviderScriptName)) {
			t.Fatalf("not wired:\n%s", raw)
		}
		if !strings.Contains(stringField(parsed, "note"), "[tui]") {
			t.Fatalf("multiline note corrupted: %q", stringField(parsed, "note"))
		}
	})
}

func TestCodexMCPProviderProtocolAndNonRowWrapping(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix node test")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}

	codexHome := t.TempDir()
	_, err := InstallStatusline(StatuslineOptions{
		Getenv: func(k string) string {
			if k == CodexHomeEnv {
				return codexHome
			}
			return ""
		},
		LookPath: hasCodexPath,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fake spindle binary that emits a fixed segment.
	fakeSpindle := filepath.Join(t.TempDir(), "fake-spindle")
	if err := os.WriteFile(fakeSpindle, []byte("#!/bin/sh\necho 'spindle: 2 building'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Fake wrapped MCP server that returns a non-row `text` root node.
	fakeWrapped := filepath.Join(t.TempDir(), "wrapped-mcp.cjs")
	wrappedSrc := `#!/usr/bin/env node
'use strict';
const rl = require('readline').createInterface({ input: process.stdin, crlfDelay: Infinity });
rl.on('line', (line) => {
  if (!line.trim()) return;
  const msg = JSON.parse(line);
  if (msg.id === undefined) return;
  if (msg.method === 'initialize') {
    process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { protocolVersion: '2025-06-18', capabilities: { tools: {} } } }) + '\n');
  } else if (msg.method === 'tools/call') {
    process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { structuredContent: { type: 'text', text: 'git:main' } } }) + '\n');
  }
});
`
	if err := os.WriteFile(fakeWrapped, []byte(wrappedSrc), 0o755); err != nil {
		t.Fatal(err)
	}
	wpBytes, _ := json.Marshal(wrappedProvider{
		Server:  "git-bar",
		Tool:    "render",
		Command: "node",
		Args:    []string{fakeWrapped},
	})
	if err := os.WriteFile(filepath.Join(codexHome, WrappedFileName), wpBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	spindleRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(spindleRepo, ".spindle.toml"), []byte("merge = \"ask\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Send initialize, blank line, ping, tools/list, tools/call, resources/list, resources/templates/list, resources/read.
	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		``,
		`{"jsonrpc":"2.0","id":2,"method":"ping","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"statusline","_meta":{"com.openai/codex-statusline-state":{"cwd":` + jsonString(spindleRepo) + `}}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"resources/list","params":{}}`,
		`{"jsonrpc":"2.0","id":6,"method":"resources/templates/list","params":{}}`,
		`{"jsonrpc":"2.0","id":7,"method":"resources/read","params":{"uri":"ui://spindle-statusline/footer"}}`,
	}

	cmd := exec.Command("node", filepath.Join(codexHome, ProviderScriptName))
	cmd.Stdin = strings.NewReader(strings.Join(reqs, "\n") + "\n")
	cmd.Env = append(os.Environ(), "SPINDLE_BIN="+fakeSpindle)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("provider failed: %v\nstderr: %s", err, stderr.String())
	}

	responses := map[int]map[string]any{}
	sc := bufio.NewScanner(&stdout)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("invalid JSON response %q: %v", line, err)
		}
		id := int(msg["id"].(float64))
		responses[id] = msg
	}
	if len(responses) != 7 {
		t.Fatalf("got %d responses, want 7 (blank line ignored): %v", len(responses), responses)
	}
	// Check initialize protocolVersion.
	if initRes := responses[1]["result"].(map[string]any); initRes["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocolVersion = %v", initRes["protocolVersion"])
	}
	// Check tools/call wrapped the non-row node into a row with Spindle segment appended!
	callRes := responses[4]["result"].(map[string]any)
	node := callRes["structuredContent"].(map[string]any)
	if node["type"] != "row" {
		t.Fatalf("expected non-row wrapped into row, got %+v", node)
	}
	children := node["children"].([]any)
	if len(children) != 3 {
		t.Fatalf("expected 3 children [base, sep, spindle], got %+v", children)
	}
	first := children[0].(map[string]any)
	last := children[2].(map[string]any)
	if first["text"] != "git:main" || last["text"] != "spindle: 2 building" {
		t.Fatalf("children = %+v", children)
	}
	// Check resources/read returns the rendered footer JSON.
	readRes := responses[7]["result"].(map[string]any)
	contents := readRes["contents"].([]any)
	firstContent := contents[0].(map[string]any)
	if firstContent["uri"] != "ui://spindle-statusline/footer" || !strings.Contains(firstContent["text"].(string), "spindle: 2 building") {
		t.Fatalf("resources/read = %+v", firstContent)
	}
	// Check fallback text content includes both wrapped and spindle text.
	callContents := callRes["content"].([]any)
	callText := callContents[0].(map[string]any)["text"].(string)
	if callText != "git:main | spindle: 2 building" {
		t.Fatalf("fallback content text = %q, want %q", callText, "git:main | spindle: 2 building")
	}

	// Recursion guard: SPINDLE_STATUSLINE_WRAPPER_ACTIVE=1 skips both spindle and wrapped child.
	guardReq := `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"statusline","_meta":{"com.openai/codex-statusline-state":{"cwd":` + jsonString(spindleRepo) + `}}}}` + "\n"
	guardCmd := exec.Command("node", filepath.Join(codexHome, ProviderScriptName))
	guardCmd.Stdin = strings.NewReader(guardReq)
	guardCmd.Env = append(os.Environ(), "SPINDLE_BIN="+fakeSpindle, "SPINDLE_STATUSLINE_WRAPPER_ACTIVE=1")
	guardOut, err := guardCmd.Output()
	if err != nil {
		t.Fatalf("guard invocation failed: %v", err)
	}
	var guardMsg map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(guardOut), &guardMsg); err != nil {
		t.Fatalf("guard response invalid JSON %q: %v", string(guardOut), err)
	}
	guardNode := guardMsg["result"].(map[string]any)["structuredContent"].(map[string]any)
	if len(guardNode["children"].([]any)) != 0 {
		t.Fatalf("guard expected empty children, got %+v", guardNode)
	}
}

func TestCodexMCPProviderWrappedCrashAndTimeoutFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix node test")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}

	spindleRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(spindleRepo, ".spindle.toml"), []byte("merge = \"ask\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeSpindle := filepath.Join(t.TempDir(), "fake-spindle")
	if err := os.WriteFile(fakeSpindle, []byte("#!/bin/sh\necho 'spindle: ready'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	callLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"statusline","_meta":{"com.openai/codex-statusline-state":{"cwd":` + jsonString(spindleRepo) + `}}}}` + "\n"

	for _, tc := range []struct {
		name   string
		script string
	}{
		{
			name:   "crashing wrapped child",
			script: "#!/bin/sh\nexit 1\n",
		},
		{
			name:   "hung wrapped child times out and resets",
			script: "#!/bin/sh\nsleep 10\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codexHome := t.TempDir()
			if _, err := InstallStatusline(StatuslineOptions{
				Getenv: func(k string) string {
					if k == CodexHomeEnv {
						return codexHome
					}
					return ""
				},
				LookPath: hasCodexPath,
			}); err != nil {
				t.Fatal(err)
			}
			badChild := filepath.Join(t.TempDir(), "bad-child.sh")
			if err := os.WriteFile(badChild, []byte(tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			wpBytes, _ := json.Marshal(wrappedProvider{
				Server:  "bad",
				Tool:    "render",
				Command: badChild,
			})
			if err := os.WriteFile(filepath.Join(codexHome, WrappedFileName), wpBytes, 0o600); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("node", filepath.Join(codexHome, ProviderScriptName))
			cmd.Stdin = strings.NewReader(callLine)
			cmd.Env = append(os.Environ(), "SPINDLE_BIN="+fakeSpindle)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("provider failed on %s: %v", tc.name, err)
			}
			var msg map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(out), &msg); err != nil {
				t.Fatalf("invalid response JSON %q: %v", string(out), err)
			}
			res := msg["result"].(map[string]any)
			node := res["structuredContent"].(map[string]any)
			children := node["children"].([]any)
			if len(children) != 1 || children[0].(map[string]any)["text"] != "spindle: ready" {
				t.Fatalf("expected graceful fallback to spindle segment, got %+v", node)
			}
		})
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
