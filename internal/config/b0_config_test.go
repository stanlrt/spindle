package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/workspace"
)

func TestMaxWritersDefaultUnset(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if cfg.Machine.MaxWriters != nil {
		t.Errorf("MaxWriters = %d, want unset", *cfg.Machine.MaxWriters)
	}
}

func TestMaxWritersUserLayer(t *testing.T) {
	setUser(t, "[machine]\nmax_writers = 3\n")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if cfg.Machine.MaxWriters == nil || *cfg.Machine.MaxWriters != 3 {
		t.Errorf("MaxWriters = %v, want 3 from user layer", cfg.Machine.MaxWriters)
	}
}

func TestMaxWritersRepoFileIsError(t *testing.T) {
	setUser(t, "")
	body := "[machine]\nmax_writers = 3\n"
	for name, root := range map[string]string{
		"spindle.toml": repoWith(t, body),
		workspace.Dir + "/spindle.toml": func() string {
			r := repoWith(t, "")
			writeFile(t, filepath.Join(r, workspace.Dir, "spindle.toml"), body)
			return r
		}(),
	} {
		_, _, err := Load(root)
		if err == nil || !strings.Contains(err.Error(), "machine.max_writers: user config only") {
			t.Errorf("%s: error = %v, want it to contain %q", name, err, "machine.max_writers: user config only")
		}
	}
}

func TestMaxWritersMustBePositive(t *testing.T) {
	for _, v := range []string{"0", "-1"} {
		setUser(t, "[machine]\nmax_writers = "+v+"\n")
		_, _, err := Load(repoWith(t, ""))
		if err == nil || !strings.Contains(err.Error(), "machine.max_writers must be positive") {
			t.Errorf("max_writers = %s: error = %v, want it to contain %q", v, err, "machine.max_writers must be positive")
		}
	}
}

func TestAgentTypeDefaults(t *testing.T) {
	setUser(t, "")
	cfg, _ := mustLoad(t, repoWith(t, ""))
	if got := cfg.AgentType("claude-code"); got != "claude" {
		t.Errorf("AgentType(claude-code) = %q, want claude", got)
	}
	if got := cfg.AgentType("no-such-harness"); got != "" {
		t.Errorf("AgentType(no-such-harness) = %q, want empty", got)
	}
}

func TestAgentTypePerLayer(t *testing.T) {
	cfg := loadWith(t, "[harnesses.codex]\nagent_type = \"user-agent\"\n", "")
	if got := cfg.AgentType("codex"); got != "user-agent" {
		t.Errorf("user layer: AgentType(codex) = %q, want user-agent", got)
	}
	cfg = loadWith(t, "[harnesses.codex]\nagent_type = \"user-agent\"\n", "[harnesses.codex]\nagent_type = \"repo-agent\"\n")
	if got := cfg.AgentType("codex"); got != "repo-agent" {
		t.Errorf("repo layer over user: AgentType(codex) = %q, want repo-agent", got)
	}
	if got := cfg.AgentType("claude-code"); got != "claude" {
		t.Errorf("untouched harness: AgentType(claude-code) = %q, want claude", got)
	}
}
