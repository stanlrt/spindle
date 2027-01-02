package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/stanlrt/spindle/internal/atomicfile"
)

const (
	// AppDataDirEnv overrides the default Antigravity CLI config directory.
	AppDataDirEnv = "ANTIGRAVITY_APP_DATA_DIR"
	// StatuslineScriptName is the Node wrapper installed in the agy config dir.
	StatuslineScriptName = "spindle-statusline.cjs"
	// StatuslineWrappedFile stores a previously configured user statusline command.
	StatuslineWrappedFile = "spindle-statusline-wrapped.json"
	// SettingsFileName is the agy CLI settings file name.
	SettingsFileName = "settings.json"
)

// StatuslineOptions controls statusline discovery and installation for agy.
type StatuslineOptions struct {
	Getenv   func(string) string
	Home     string
	LookPath func(string) (string, error) // nil defaults to exec.LookPath
}

// StatuslinePlan describes the exact changes needed to wire Spindle into agy's
// status line. Call Apply to persist them atomically.
type StatuslinePlan struct {
	Skipped      bool
	NeedsChange  bool
	ConfigDir    string
	SettingsPath string
	ScriptPath   string
	WrappedPath  string
	WrapCommand  string
	Summary      []string

	writeScript   bool
	writeWrapped  bool
	writeSettings bool
	settingsData  []byte
	wrappedData   []byte
}

// StatuslineCheckState describes the live status of agy's statusline wiring
// for spindle doctor.
type StatuslineCheckState struct {
	Skipped      bool
	Configured   bool
	ConfigDir    string
	SettingsPath string
	ScriptPath   string
	Detail       string
}

// ConfigDir resolves the Antigravity CLI configuration directory, respecting
// ANTIGRAVITY_APP_DATA_DIR before falling back to <home>/.gemini/antigravity-cli.
func ConfigDir(getenv func(string) string, home string) string {
	if getenv != nil {
		if d := strings.TrimSpace(getenv(AppDataDirEnv)); d != "" {
			if abs, err := filepath.Abs(d); err == nil {
				return abs
			}
			return filepath.Clean(d)
		}
	}
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// ShouldConfigure reports whether agy statusline setup should run: it
// fast-skips when agy is not on PATH and the config directory does not exist.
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

// PlanStatusline inspects agy's config directory and settings.json without
// writing anything and returns the exact plan to configure Spindle's statusline.
func PlanStatusline(opts StatuslineOptions) (*StatuslinePlan, error) {
	dir, ok := ShouldConfigure(opts)
	if !ok {
		return &StatuslinePlan{Skipped: true, ConfigDir: dir}, nil
	}
	plan := &StatuslinePlan{
		ConfigDir:    dir,
		SettingsPath: filepath.Join(dir, SettingsFileName),
		ScriptPath:   filepath.Join(dir, StatuslineScriptName),
		WrappedPath:  filepath.Join(dir, StatuslineWrappedFile),
	}

	root, exists, err := loadJSONObject(plan.SettingsPath)
	if err != nil {
		return nil, fmt.Errorf("agy statusline: %w", err)
	}

	var statusObj jsonObject
	hasStatusObj := false
	if raw, has := root.get("statusLine"); has && !isJSONNull(raw) {
		parsed, perr := parseJSONObject(raw)
		if perr != nil {
			return nil, fmt.Errorf("agy statusline: %s: \"statusLine\" is not an object", plan.SettingsPath)
		}
		statusObj = parsed
		hasStatusObj = true
	}

	var existingCmd string
	if hasStatusObj {
		if raw, has := statusObj.get("command"); has && !isJSONNull(raw) {
			if uerr := json.Unmarshal(raw, &existingCmd); uerr != nil {
				return nil, fmt.Errorf("agy statusline: %s: \"statusLine.command\" is not a string", plan.SettingsPath)
			}
			existingCmd = strings.TrimSpace(existingCmd)
		}
	}

	alreadySpindle := isSpindleStatuslineCommand(existingCmd, plan.ScriptPath)
	bareWrapper := alreadySpindle && isBareWrapperCommand(existingCmd)
	desiredCmd := formatStatuslineCommand(resolveNodeBin(opts.LookPath), plan.ScriptPath)

	// Always keep the wrapper script up to date unless the user already wired a
	// direct `spindle statusline` command instead of spindle-statusline.cjs.
	_, refsWrapper := referencedWrapperScriptPath(existingCmd)
	usesWrapperScript := !alreadySpindle || refsWrapper
	if usesWrapperScript && scriptNeedsWrite(plan.ScriptPath, []byte(statuslineScriptSource)) {
		plan.writeScript = true
		plan.NeedsChange = true
		plan.Summary = append(plan.Summary, "install agy statusline wrapper "+plan.ScriptPath)
	}

	if !alreadySpindle || bareWrapper {
		if !alreadySpindle && existingCmd != "" {
			wrappedBytes, merr := marshalWrappedCommand(existingCmd)
			if merr != nil {
				return nil, merr
			}
			plan.WrapCommand = existingCmd
			plan.writeWrapped = true
			plan.wrappedData = wrappedBytes
			plan.Summary = append(plan.Summary, fmt.Sprintf("wrap existing agy statusline %q in %s", existingCmd, plan.WrappedPath))
		}
		if !hasStatusObj {
			statusObj = jsonObject{}
		}
		statusObj.set("command", mustRawJSON(desiredCmd))
		if !alreadySpindle {
			if existingCmd == "" && !hasStatusObj {
				statusObj.set("stack_with_default", mustRawJSON(true))
			} else if existingCmd == "" {
				if _, hasStack := statusObj.get("stack_with_default"); !hasStack {
					statusObj.set("stack_with_default", mustRawJSON(true))
				}
			}
		}
		root.set("statusLine", statusObj.marshal())
		formatted, ferr := formatJSONObject(root)
		if ferr != nil {
			return nil, fmt.Errorf("agy statusline: %w", ferr)
		}
		plan.writeSettings = true
		plan.settingsData = formatted
		plan.NeedsChange = true
		action := "configure"
		switch {
		case bareWrapper:
			action = "upgrade"
		case exists:
			action = "update"
		}
		plan.Summary = append(plan.Summary, fmt.Sprintf("%s agy statusline in %s", action, plan.SettingsPath))
	}

	return plan, nil
}

// Apply writes the planned wrapper script, wrapped-command metadata (if any),
// and settings.json atomically. It performs zero writes when NeedsChange is false.
func (p *StatuslinePlan) Apply() error {
	if p == nil || p.Skipped || !p.NeedsChange {
		return nil
	}
	if err := os.MkdirAll(p.ConfigDir, 0o700); err != nil {
		return fmt.Errorf("agy statusline: create %s: %w", p.ConfigDir, err)
	}
	if p.writeScript {
		if err := atomicfile.Write(p.ConfigDir, StatuslineScriptName, []byte(statuslineScriptSource), 0o755); err != nil {
			return fmt.Errorf("agy statusline: %w", err)
		}
	}
	if p.writeWrapped {
		if err := atomicfile.Write(p.ConfigDir, StatuslineWrappedFile, p.wrappedData, 0o600); err != nil {
			return fmt.Errorf("agy statusline: %w", err)
		}
	}
	if p.writeSettings {
		if err := backupOnce(p.SettingsPath); err != nil {
			return fmt.Errorf("agy statusline: %w", err)
		}
		if err := atomicfile.Write(p.ConfigDir, SettingsFileName, p.settingsData, 0o600); err != nil {
			return fmt.Errorf("agy statusline: %w", err)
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

// InstallStatusline plans and applies agy statusline configuration in one step.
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

// CheckStatusline inspects agy's statusline wiring without modifying disk.
func CheckStatusline(opts StatuslineOptions) StatuslineCheckState {
	dir, ok := ShouldConfigure(opts)
	if !ok {
		return StatuslineCheckState{Skipped: true, ConfigDir: dir}
	}
	settingsPath := filepath.Join(dir, SettingsFileName)
	scriptPath := filepath.Join(dir, StatuslineScriptName)
	state := StatuslineCheckState{
		ConfigDir:    dir,
		SettingsPath: settingsPath,
		ScriptPath:   scriptPath,
	}
	root, exists, err := loadJSONObject(settingsPath)
	if err != nil {
		state.Detail = err.Error()
		return state
	}
	if !exists {
		state.Detail = "not configured in " + settingsPath
		return state
	}
	raw, has := root.get("statusLine")
	if !has || isJSONNull(raw) {
		state.Detail = "not configured in " + settingsPath
		return state
	}
	statusObj, err := parseJSONObject(raw)
	if err != nil {
		state.Detail = settingsPath + ": statusLine is not an object"
		return state
	}
	var cmd string
	if cRaw, has := statusObj.get("command"); has && !isJSONNull(cRaw) {
		if err := json.Unmarshal(cRaw, &cmd); err != nil {
			state.Detail = settingsPath + ": statusLine.command is not a string"
			return state
		}
	}
	if !isSpindleStatuslineCommand(strings.TrimSpace(cmd), scriptPath) {
		state.Detail = "not configured in " + settingsPath
		return state
	}
	if refPath, ok := referencedWrapperScriptPath(cmd); ok {
		checkPath := refPath
		if !filepath.IsAbs(checkPath) {
			checkPath = scriptPath
		}
		state.ScriptPath = checkPath
		fi, err := os.Stat(checkPath)
		if err != nil {
			state.Detail = "wrapper script missing at " + checkPath
			return state
		}
		if isBareWrapperCommand(cmd) && runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0 {
			state.Detail = "wrapper script is not executable at " + checkPath
			return state
		}
	}
	state.Configured = true
	state.Detail = settingsPath
	return state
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

func resolveNodeBin(lookPath func(string) (string, error)) string {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if bin, err := lookPath("node"); err == nil && strings.TrimSpace(bin) != "" {
		return strings.TrimSpace(bin)
	}
	return "node"
}

func formatShellArg(p string) string {
	return formatShellArgForOS(p, runtime.GOOS == "windows")
}

func formatShellArgForOS(p string, isWin bool) string {
	if isSafeBarePathForOS(p, isWin) {
		return p
	}
	if isWin {
		var b strings.Builder
		b.WriteByte('"')
		for i := 0; i < len(p); i++ {
			if p[i] == '"' {
				b.WriteString(`\"`)
			} else {
				b.WriteByte(p[i])
			}
		}
		b.WriteByte('"')
		return b.String()
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

func formatStatuslineCommand(nodeBin, scriptPath string) string {
	return formatStatuslineCommandForOS(nodeBin, scriptPath, runtime.GOOS == "windows")
}

func formatStatuslineCommandForOS(nodeBin, scriptPath string, isWin bool) string {
	nodeBin = strings.TrimSpace(nodeBin)
	if nodeBin == "" {
		nodeBin = "node"
	}
	return formatShellArgForOS(nodeBin, isWin) + " " + formatShellArgForOS(scriptPath, isWin)
}

func isBareWrapperCommand(cmd string) bool {
	return isBareWrapperCommandForOS(cmd, runtime.GOOS == "windows")
}

func isBareWrapperCommandForOS(cmd string, isWin bool) bool {
	words := splitShellWordsForOS(strings.TrimSpace(cmd), isWin)
	return len(words) >= 1 && isScriptBaseName(words[0], isWin)
}

func isSafeBarePath(p string) bool {
	return isSafeBarePathForOS(p, runtime.GOOS == "windows")
}

func isSafeBarePathForOS(p string, isWin bool) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '.' || c == '_' || c == '-' || c == ':' || (isWin && c == '\\') {
			continue
		}
		return false
	}
	return true
}

func baseNameForOS(p string, isWin bool) string {
	if p == "" {
		return ""
	}
	if isWin {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	return path.Base(p)
}

func isScriptBaseName(p string, isWin bool) bool {
	base := baseNameForOS(p, isWin)
	if isWin {
		return strings.EqualFold(base, StatuslineScriptName)
	}
	return base == StatuslineScriptName
}

func isNodeExecutable(base string) bool {
	return strings.EqualFold(base, "node") || strings.EqualFold(base, "node.exe")
}

func isSpindleExecutable(base string) bool {
	return strings.EqualFold(base, "spindle") || strings.EqualFold(base, "spindle.exe")
}

func referencedWrapperScriptPath(cmd string) (string, bool) {
	return referencedWrapperScriptPathForOS(cmd, runtime.GOOS == "windows")
}

func referencedWrapperScriptPathForOS(cmd string, isWin bool) (string, bool) {
	words := splitShellWordsForOS(cmd, isWin)
	for _, w := range words {
		if isScriptBaseName(w, isWin) {
			return w, true
		}
	}
	return "", false
}

func isSpindleStatuslineCommand(cmd, scriptPath string) bool {
	return isSpindleStatuslineCommandForOS(cmd, scriptPath, runtime.GOOS == "windows")
}

func isSpindleStatuslineCommandForOS(cmd, scriptPath string, isWin bool) bool {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return false
	}
	if cmd == scriptPath || cmd == formatShellArgForOS(scriptPath, isWin) {
		return true
	}
	words := splitShellWordsForOS(cmd, isWin)
	if len(words) == 0 {
		return false
	}
	if isScriptBaseName(words[0], isWin) {
		return true
	}
	first := baseNameForOS(words[0], isWin)
	if isNodeExecutable(first) {
		if len(words) >= 2 && isScriptBaseName(words[1], isWin) {
			return true
		}
	}
	if isSpindleExecutable(first) {
		if len(words) >= 2 && words[1] == "statusline" {
			return true
		}
	}
	return false
}

// splitShellWords tokenizes a simple shell command honoring single and double
// quotes so quoted binary paths are matched accurately. On Windows, backslashes
// outside quotes and inside double quotes (except before `"`) are kept literal
// so drive and UNC paths are not mangled.
func splitShellWords(s string) []string {
	return splitShellWordsForOS(s, runtime.GOOS == "windows")
}

func splitShellWordsForOS(s string, isWin bool) []string {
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
			if quote == '"' && c == '\\' && i+1 < len(s) {
				next := s[i+1]
				if (!isWin) || next == '"' {
					i++
					cur.WriteByte(next)
					continue
				}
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
		case '\\':
			if !isWin && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				inToken = true
			} else {
				cur.WriteByte(c)
				inToken = true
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

func marshalWrappedCommand(cmd string) ([]byte, error) {
	payload := struct {
		Command string `json:"command"`
	}{Command: cmd}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type jsonMember struct {
	key string
	val json.RawMessage
}

type jsonObject []jsonMember

func loadJSONObject(path string) (jsonObject, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return jsonObject{}, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	obj, err := parseJSONObject(data)
	if err != nil {
		return nil, true, fmt.Errorf("parse %s: %w", path, err)
	}
	return obj, true, nil
}

func parseJSONObject(raw []byte) (jsonObject, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not a JSON object")
	}
	obj := jsonObject{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := kt.(string)
		if !ok {
			return nil, errors.New("object key is not a string")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		obj = append(obj, jsonMember{key: key, val: v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("trailing data after JSON object")
	}
	return obj, nil
}

func (o jsonObject) get(key string) (json.RawMessage, bool) {
	for i := len(o) - 1; i >= 0; i-- {
		if o[i].key == key {
			return o[i].val, true
		}
	}
	return nil, false
}

func (o *jsonObject) set(key string, val json.RawMessage) {
	for i := len(*o) - 1; i >= 0; i-- {
		if (*o)[i].key == key {
			(*o)[i].val = val
			return
		}
	}
	*o = append(*o, jsonMember{key: key, val: val})
}

func (o jsonObject) marshal() []byte {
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

func formatJSONObject(o jsonObject) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Indent(&out, o.marshal(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func mustRawJSON(v any) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

const statuslineScriptSource = `#!/usr/bin/env node
'use strict';

process.stdout.on('error', () => process.exit(0));

const fs = require('fs');
const path = require('path');
const { spawnSync } = require('child_process');

const TIMEOUT_MS = 2500;
const GUARD_ENV = 'SPINDLE_STATUSLINE_WRAPPER_ACTIVE';

if (process.env[GUARD_ENV] === '1') {
  process.exit(0);
}

let stdinBuf = Buffer.alloc(0);
if (!process.stdin.isTTY) {
  try {
    stdinBuf = fs.readFileSync(0);
  } catch {
    stdinBuf = Buffer.alloc(0);
  }
}

let state = {};
if (stdinBuf.length > 0) {
  try {
    const parsed = JSON.parse(stdinBuf.toString('utf8'));
    if (parsed && typeof parsed === 'object') {
      state = parsed;
    }
  } catch {
    state = {};
  }
}

const startDir = (state.workspace && typeof state.workspace.current_dir === 'string' && state.workspace.current_dir)
  || (typeof state.cwd === 'string' && state.cwd)
  || process.cwd();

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

function loadWrappedCommand() {
  const wrappedPath = path.join(__dirname, 'spindle-statusline-wrapped.json');
  try {
    const raw = fs.readFileSync(wrappedPath, 'utf8');
    const doc = JSON.parse(raw);
    if (doc && typeof doc.command === 'string' && doc.command.trim() !== '') {
      return doc.command.trim();
    }
  } catch {
    return '';
  }
  return '';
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

function runWrapped(cmd, inputBuf, env) {
  if (!cmd) return;
  const res = spawnSync(cmd, {
    shell: true,
    input: inputBuf,
    encoding: 'buffer',
    timeout: TIMEOUT_MS,
    env,
  });
  if (res.stdout && res.stdout.length > 0) {
    process.stdout.write(res.stdout);
  }
}

const childEnv = Object.assign({}, process.env, { [GUARD_ENV]: '1' });
const wrapped = loadWrappedCommand();
const repoRoot = findSpindleRoot(startDir);

if (!repoRoot) {
  runWrapped(wrapped, stdinBuf, childEnv);
  process.exit(0);
}

const spindleBin = resolveSpindleBin(repoRoot);
const args = wrapped ? ['statusline', '--wrap-command', wrapped] : ['statusline'];
const res = spawnSync(spindleBin, args, {
  input: stdinBuf,
  encoding: 'buffer',
  timeout: TIMEOUT_MS,
  env: childEnv,
});

// Ignore EPIPE on stdin write when the child exited cleanly without reading all input.
const okErr = !res.error || res.error.code === 'EPIPE';
if (okErr && !res.signal && res.status === 0) {
  if (res.stdout && res.stdout.length > 0) {
    process.stdout.write(res.stdout);
  }
  process.exit(0);
}

// Exit code 1 with empty stderr indicates spindle statusline ran cleanly (and
// already executed --wrap-command) but both segments were empty; do not run
// the wrapped command a second time.
if (okErr && !res.signal && res.status === 1 && (!res.stderr || res.stderr.length === 0)) {
  process.exit(0);
}

if (wrapped) {
  runWrapped(wrapped, stdinBuf, childEnv);
}
process.exit(0);
`
