package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRootSpindleTOML(t *testing.T) {
	setUser(t, "")
	data, err := os.ReadFile(filepath.Join("..", "..", "spindle.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// Load from a copy so a developer's local .spindle/spindle.toml cannot affect it.
	root := repoWith(t, string(data))
	cfg, _, err := Load(root)
	if err != nil {
		t.Fatalf("Load root spindle.toml: %v", err)
	}
	if len(cfg.Warnings) > 0 {
		t.Fatalf("root spindle.toml produced warnings: %v", cfg.Warnings)
	}
	gates := cfg.Gates["always"]
	if len(gates) != 1 {
		t.Fatalf("got %d always gates (%+v), want 1", len(gates), gates)
	}
	want := Gate{
		Name:   "check",
		Cmd:    "bash scripts/check.sh",
		Scoped: "bash scripts/scoped-check.sh {dirs}",
	}
	if gates[0] != want {
		t.Errorf("got gate %+v, want %+v", gates[0], want)
	}
}
