package gate

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/testutil"
)

func TestParseTier(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Tier
		bad  bool
	}{
		{"", TierEdited, false},
		{"edited", TierEdited, false},
		{"EDITED", TierEdited, false},
		{"affected", TierAffected, false},
		{"full", TierFull, false},
		{"fast", "", true},
	} {
		got, err := ParseTier(tc.in)
		if (err != nil) != tc.bad || got != tc.want {
			t.Errorf("ParseTier(%q) = %q, %v; want %q, bad=%v", tc.in, got, err, tc.want, tc.bad)
		}
	}
}

func TestSelectForTier(t *testing.T) {
	gates := []Gate{
		{Name: "fast", When: AtEdit, Blocks: Yes, Inputs: []string{"src/**"}},
		{Name: "proposed-fast", When: AtEdit, Blocks: Proposed, Inputs: []string{"src/**"}},
		{Name: "withdrawn", When: AtEdit, Blocks: No, Inputs: []string{"src/**"}},
		{Name: "slow-land", When: AtLanding, Blocks: Yes, Inputs: []string{"src/**"}},
		{Name: "docs", When: AtEdit, Blocks: Yes, Inputs: []string{"docs/**"}},
	}
	if got := names(SelectForTier(gates, TierEdited, []string{"src/a.go"})); !slices.Equal(got, []string{"fast", "proposed-fast"}) {
		t.Errorf("edited = %q, want [fast proposed-fast]", got)
	}
	if got := names(SelectForTier(gates, TierEdited, []string{"docs/spindle/tasks/a/task.toml"})); len(got) != 0 {
		t.Errorf("edited task file = %q, want empty", got)
	}
	if got := names(SelectForTier(gates, TierFull, nil)); !slices.Equal(got, []string{"fast", "proposed-fast", "slow-land", "docs"}) {
		t.Errorf("full = %q, want all non-withdrawn gates", got)
	}
}

func TestRunTierDelegationAndFallback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logs := t.TempDir()
	ctx := context.Background()

	gates := []Gate{
		{Name: "fast", When: AtEdit, Blocks: Yes, Inputs: []string{"src/**"}, Cmd: "true", Budget: 5 * time.Second},
		{Name: "slow", When: AtLanding, Blocks: Yes, Inputs: []string{"src/**"}, Cmd: "true", Budget: 5 * time.Second},
		{Name: "prop-fail", When: AtEdit, Blocks: Proposed, Inputs: []string{"src/**"}, Cmd: "false", Budget: 5 * time.Second},
	}

	// 1. Edited without repo command runs matching AtEdit gates.
	rep, err := RunTier(ctx, Shell{}, dir, "abc123", gates, TierEdited, []string{"src/main.go"}, TierCommands{}, logs)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Delegated || len(rep.Results) != 2 {
		t.Fatalf("edited report = %+v", rep)
	}
	if rep.Passed() {
		t.Error("Passed() should be false when proposed gate failed")
	}
	if !rep.BlockingPassed() {
		t.Error("BlockingPassed() should be true when only proposed gate failed")
	}

	// 2. Edited with repo command delegates to configured command.
	marker := filepath.Join(dir, "edited.out")
	cfg := TierCommands{Edited: `printf '%s:%s' "$SPINDLE_TIER" "$SPINDLE_CHANGED" > ` + marker}
	rep, err = RunTier(ctx, Shell{}, dir, "abc123", gates, TierEdited, []string{"src/a.go", "src/b.go"}, cfg, logs)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Delegated || !rep.Passed() {
		t.Fatalf("delegated edited report = %+v", rep)
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "edited:src/a.go\nsrc/b.go" {
		t.Errorf("delegated output = %q, %v", string(data), err)
	}

	// 3. Affected without repo command falls back cleanly and reports it.
	rep, err = RunTier(ctx, Shell{}, dir, "abc123", gates, TierAffected, []string{"src/a.go"}, TierCommands{}, logs)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Delegated || rep.Fallback == "" || len(rep.Results) != 2 {
		t.Fatalf("affected fallback report = %+v", rep)
	}

	// 4. Affected with repo command delegates to it.
	rep, err = RunTier(ctx, Shell{}, dir, "abc123", gates, TierAffected, []string{"src/a.go"}, TierCommands{Affected: "true"}, logs)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Delegated || rep.Fallback != "" || !rep.Passed() {
		t.Fatalf("affected delegated report = %+v", rep)
	}

	// 5. Full runs all active gates including AtLanding regardless of changed list.
	rep, err = RunTier(ctx, Shell{}, dir, "abc123", gates, TierFull, nil, TierCommands{Full: "true"}, logs)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Delegated || len(rep.Results) != 3 {
		t.Fatalf("full report = %+v, want delegated + 3 gates", rep)
	}
	if !rep.BlockingPassed() {
		t.Error("full BlockingPassed() should be true")
	}
}

func TestChangedSinceAndLastGreen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	testutil.RunGit(t, dir, "init", "-q", "-b", "main")
	testutil.RunGit(t, dir, "config", "user.name", "Test")
	testutil.RunGit(t, dir, "config", "user.email", "test@example.com")
	testutil.RunGit(t, dir, "config", "commit.gpgsign", "false")
	write(t, filepath.Join(dir, "a.txt"), "one\n")
	testutil.RunGit(t, dir, "add", "-A")
	testutil.RunGit(t, dir, "commit", "-q", "-m", "init")
	base := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))

	write(t, filepath.Join(dir, "a.txt"), "two\n")
	write(t, filepath.Join(dir, "new.txt"), "hi\n")
	write(t, filepath.Join(dir, "docs/spindle/tasks/t1/task.toml"), "title = \"x\"\n")

	changed, err := ChangedSince(context.Background(), dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changed, []string{"a.txt", "new.txt"}) {
		t.Errorf("ChangedSince = %q, want [a.txt new.txt]", changed)
	}

	spindleDir := filepath.Join(dir, ".git", "spindle")
	if got := LastGreen(spindleDir); got != "" {
		t.Errorf("initial LastGreen = %q", got)
	}
	if err := SaveLastGreen(spindleDir, base); err != nil {
		t.Fatal(err)
	}
	if got := LastGreen(spindleDir); got != base {
		t.Errorf("LastGreen = %q, want %q", got, base)
	}
}
