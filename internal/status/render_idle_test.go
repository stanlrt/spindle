package status

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stanlrt/spindle/internal/graph"
)

func TestRenderIdleAlert(t *testing.T) {
	s := &Snapshot{Schema: Schema, Run: "r", Active: true, Phase: "gates",
		Alert:   &Alert{Kind: graph.AlertIdle, Step: "gate/check", Reason: "job j1 idle since 10:00: no CPU or output"},
		Running: []string{}, Next: []string{}}
	for _, tc := range []struct {
		env  LineEnv
		want string
	}{
		{LineEnv{Width: 120}, "⌛ idle: job j1 idle since 10:00: no CPU or output"},
		{LineEnv{Width: 80}, "⌛ idle: job j1 idle since 10:00: no CPU or output"},
		{LineEnv{Width: 80, ASCII: true}, "~ idle: job j1 idle since 10:00: no CPU or output"},
		{LineEnv{Width: 40}, "⌛ idle"},
		{LineEnv{Width: 40, ASCII: true}, "~ idle"},
		{LineEnv{Width: 40, Color: true}, "\x1b[33m⌛ idle\x1b[0m"},
	} {
		if got := RenderLine(s, tc.env); got != tc.want {
			t.Errorf("env %+v: got %q, want %q", tc.env, got, tc.want)
		}
	}
}

func TestFindRoot(t *testing.T) {
	root := t.TempDir()
	if err := Write(root, Snapshot{Schema: Schema, Run: "r"}); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, ok := FindRoot(sub); !ok || got != root {
		t.Fatalf("FindRoot = %q, %v", got, ok)
	}
	if _, ok := FindRoot(t.TempDir()); ok {
		t.Fatal("FindRoot found a root in an empty dir")
	}
}
