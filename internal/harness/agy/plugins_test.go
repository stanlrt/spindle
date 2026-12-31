package agy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestIsLegacyPluginName(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"superpowers", true},
		{"superpowers-custom", true},
		{"superpowers@official", true},
		{"superpowers-custom@local", true},
		{" superpowers-custom ", true},
		{"superpowers-extra", false},
		{"spindle", false},
		{"spindle@spindle", false},
		{"", false},
	} {
		if got := IsLegacyPluginName(tc.name); got != tc.want {
			t.Errorf("IsLegacyPluginName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestParseLegacyEnabled(t *testing.T) {
	raw := `[
		{"name": "spindle", "enabled": true},
		{"name": "superpowers-custom", "enabled": true},
		{"name": "superpowers", "enabled": true},
		{"name": "superpowers@disabled", "enabled": false},
		{"name": "superpowers", "enabled": true}
	]`
	got, err := ParseLegacyEnabled([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"superpowers", "superpowers-custom"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseLegacyEnabled = %v, want %v", got, want)
	}

	// Wrapped object format also accepted.
	wrapped := `{"plugins":[{"name":"superpowers-custom@local","enabled":true}]}`
	got, err = ParseLegacyEnabled([]byte(wrapped))
	if err != nil || !reflect.DeepEqual(got, []string{"superpowers-custom@local"}) {
		t.Fatalf("wrapped ParseLegacyEnabled = %v, %v", got, err)
	}

	// Empty output is a clean no-op.
	if got, err := ParseLegacyEnabled([]byte("   ")); err != nil || len(got) != 0 {
		t.Fatalf("empty ParseLegacyEnabled = %v, %v", got, err)
	}

	// Malformed JSON returns an error.
	if _, err := ParseLegacyEnabled([]byte("{bad")); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}

func TestDisableLegacyPluginsAndDefaultRunner(t *testing.T) {
	ctx := context.Background()

	// DefaultRunner returns nil when agy is not on PATH.
	if r := DefaultRunner(func(string) (string, error) { return "", errors.New("not found") }); r != nil {
		t.Fatal("expected nil runner when binary missing")
	}

	// Nil runner is a safe no-op.
	if d, err := DisableLegacyPlugins(ctx, nil); err != nil || len(d) != 0 {
		t.Fatalf("nil runner: %v, %v", d, err)
	}

	// Fake runner tracks list and disable invocations.
	var calls [][]string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) >= 2 && args[0] == "plugin" && args[1] == "list" {
			return []byte(`[{"name":"superpowers-custom","enabled":true},{"name":"superpowers","enabled":true},{"name":"other","enabled":true}]`), nil
		}
		return nil, nil
	}
	disabled, err := DisableLegacyPlugins(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"superpowers", "superpowers-custom"}
	if !reflect.DeepEqual(disabled, want) {
		t.Fatalf("disabled = %v, want %v", disabled, want)
	}
	if len(calls) != 3 || strings.Join(calls[1], " ") != "plugin disable superpowers" || strings.Join(calls[2], " ") != "plugin disable superpowers-custom" {
		t.Fatalf("calls = %v", calls)
	}

	// Error during disable stops and returns error.
	failRun := func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[1] == "list" {
			return []byte(`[{"name":"superpowers","enabled":true}]`), nil
		}
		return nil, errors.New("boom")
	}
	if _, err := DisableLegacyPlugins(ctx, failRun); err == nil || !strings.Contains(err.Error(), "superpowers") {
		t.Fatalf("expected disable error, got %v", err)
	}
}

func TestHasSuperpowersPluginDirAndDisableIfInstalled(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()

	// Missing directory -> false and zero runner calls.
	if HasSuperpowersPluginDir(home) {
		t.Fatal("expected false when plugins dir missing")
	}
	called := false
	run := func(_ context.Context, args ...string) ([]byte, error) {
		called = true
		if len(args) >= 2 && args[1] == "list" {
			return []byte(`[{"name":"superpowers-custom","enabled":true}]`), nil
		}
		return nil, nil
	}
	if d, err := DisableLegacyPluginsIfInstalled(ctx, home, run); err != nil || len(d) != 0 || called {
		t.Fatalf("expected zero-cost no-op: d=%v err=%v called=%v", d, err, called)
	}

	// Unrelated plugin directory -> still false and zero runner calls.
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "config", "plugins", "other-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if HasSuperpowersPluginDir(home) {
		t.Fatal("expected false for unrelated plugin dir")
	}
	if d, err := DisableLegacyPluginsIfInstalled(ctx, home, run); err != nil || len(d) != 0 || called {
		t.Fatalf("expected zero-cost no-op for unrelated plugin: d=%v err=%v called=%v", d, err, called)
	}

	// superpowers-custom directory present -> invokes runner and disables.
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "config", "plugins", "superpowers-custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !HasSuperpowersPluginDir(home) {
		t.Fatal("expected true when superpowers-custom dir exists")
	}
	d, err := DisableLegacyPluginsIfInstalled(ctx, home, run)
	if err != nil || !called || !reflect.DeepEqual(d, []string{"superpowers-custom"}) {
		t.Fatalf("DisableLegacyPluginsIfInstalled = %v, %v (called=%v)", d, err, called)
	}
}
