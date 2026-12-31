// Package agy manages Antigravity CLI plugin inspection and legacy-plugin
// disabling (superpowers and superpowers-custom).
package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// CLI is the name of the Antigravity command-line tool.
const CLI = "agy"

// LegacyPlugins are the legacy plugin names that conflict with Spindle.
var LegacyPlugins = []string{"superpowers", "superpowers-custom"}

// Plugin describes one entry returned by `agy plugin list --json`.
type Plugin struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// Runner executes `agy` with args and returns stdout. A nil Runner means the
// CLI is not available on PATH.
type Runner func(ctx context.Context, args ...string) ([]byte, error)

// DefaultRunner returns a Runner backed by the `agy` binary on PATH, or nil
// when `agy` is not installed. When lookPath is nil, exec.LookPath is used.
func DefaultRunner(lookPath func(string) (string, error)) Runner {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	bin, err := lookPath(CLI)
	if err != nil || strings.TrimSpace(bin) == "" {
		return nil
	}
	return func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, bin, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				return stdout.Bytes(), fmt.Errorf("%w: %s", err, msg)
			}
			return stdout.Bytes(), err
		}
		return stdout.Bytes(), nil
	}
}

// IsLegacyPluginName reports whether name matches a legacy plugin exactly
// ("superpowers" or "superpowers-custom") or with a "@<marketplace>" suffix.
func IsLegacyPluginName(name string) bool {
	base, _, _ := strings.Cut(strings.TrimSpace(name), "@")
	for _, l := range LegacyPlugins {
		if base == l {
			return true
		}
	}
	return false
}

// ParseLegacyEnabled parses JSON output from `agy plugin list --json` and
// returns the sorted, deduplicated names of enabled legacy plugins.
func ParseLegacyEnabled(raw []byte) ([]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var plugins []Plugin
	if err := json.Unmarshal(trimmed, &plugins); err != nil {
		var wrapped struct {
			Plugins []Plugin `json:"plugins"`
		}
		if werr := json.Unmarshal(trimmed, &wrapped); werr != nil {
			return nil, fmt.Errorf("agy: parse plugin list: %w", err)
		}
		plugins = wrapped.Plugins
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range plugins {
		name := strings.TrimSpace(p.Name)
		if !p.Enabled || name == "" || !IsLegacyPluginName(name) || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// ListLegacyEnabled runs `agy plugin list --json` via run and returns all
// enabled legacy plugin names, sorted. Returns nil, nil when run is nil.
func ListLegacyEnabled(ctx context.Context, run Runner) ([]string, error) {
	if run == nil {
		return nil, nil
	}
	out, err := run(ctx, "plugin", "list", "--json")
	if err != nil {
		return nil, fmt.Errorf("agy: plugin list: %w", err)
	}
	return ParseLegacyEnabled(out)
}

// DisableLegacyPlugins disables every enabled legacy plugin reported by
// `agy plugin list --json` via `agy plugin disable <name>`. Returns the sorted
// list of disabled plugin names (or nil, nil when run is nil or none are
// enabled).
func DisableLegacyPlugins(ctx context.Context, run Runner) ([]string, error) {
	if run == nil {
		return nil, nil
	}
	names, err := ListLegacyEnabled(ctx, run)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	var disabled []string
	for _, name := range names {
		if _, derr := run(ctx, "plugin", "disable", name); derr != nil {
			return disabled, fmt.Errorf("agy: plugin disable %s: %w", name, derr)
		}
		disabled = append(disabled, name)
	}
	return disabled, nil
}

// HasSuperpowersPluginDir performs a fast filesystem check for any
// "superpowers*" entry under <home>/.gemini/config/plugins so SessionStart
// hooks pay zero subprocess cost when no legacy plugins are installed.
func HasSuperpowersPluginDir(home string) bool {
	if strings.TrimSpace(home) == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(home, ".gemini", "config", "plugins"))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "superpowers") {
			return true
		}
	}
	return false
}

// DisableLegacyPluginsIfInstalled checks HasSuperpowersPluginDir(home) first
// and only invokes run when a superpowers* directory exists under
// <home>/.gemini/config/plugins.
func DisableLegacyPluginsIfInstalled(ctx context.Context, home string, run Runner) ([]string, error) {
	if !HasSuperpowersPluginDir(home) || run == nil {
		return nil, nil
	}
	return DisableLegacyPlugins(ctx, run)
}
