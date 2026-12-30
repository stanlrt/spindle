package nudge

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestIsExcludedPath(t *testing.T) {
	excluded := []string{
		"docs/spindle",
		"docs/spindle/control.toml",
		"docs/spindle/parity.toml",
		"docs/spindle/closed.tsv",
		"docs/spindle/closed/export-csv.tsv",
		"docs/spindle/tasks/export-csv/task.toml",
		"docs/spindle/tasks/export-csv/spec.md",
		"docs/spindle/tasks/export-csv/checks/roundtrip.sh",
		"docs/spindle/gates/import-check/gate.toml",
		"docs/spindle/2026-12-27-feat-repo-graph-dispatcher/spec.md",
		"./docs/spindle/control.toml",
		`docs\spindle\tasks\export-csv\spec.md`,
		".spindle",
		".spindle/drafts/export-csv/task.toml",
		".spindle/drafts/export-csv/spec.md",
		".spindle/report.toml",
		".spindle/claim.json",
		".spindle/notes/summary.md",
		".spindle/records/task-1/1/log.txt",
		"./.spindle/report.toml",
		`.spindle\drafts\task-1\spec.md`,
	}
	for _, p := range excluded {
		if !IsExcludedPath(p) {
			t.Errorf("IsExcludedPath(%q) = false, want true", p)
		}
	}

	counted := []string{
		"",
		".",
		"   ",
		"internal/nudge/tracker.go",
		"cmd/spindle/main.go",
		"README.md",
		"docs/README.md",
		"docs/spindle-extra/spec.md",
		".spindle-other/notes.md",
		"docs/spindle/../internal/app.go",
		".spindle/../go.mod",
		`docs\spindle\..\internal\app.go`,
	}
	for _, p := range counted {
		if IsExcludedPath(p) {
			t.Errorf("IsExcludedPath(%q) = true, want false", p)
		}
	}

	// Custom globs extend exclusions.
	if !IsExcludedPath("docs/notes/design.md", "docs/notes/**") {
		t.Error("expected custom glob docs/notes/** to exclude docs/notes/design.md")
	}
	if IsExcludedPath("internal/notes/design.md", "docs/notes/**") {
		t.Error("custom glob docs/notes/** should not exclude internal/notes/design.md")
	}
	// Empty custom glob must never accidentally match everything.
	if IsExcludedPath("internal/app.go", "") {
		t.Error("empty custom glob must not exclude internal/app.go")
	}
	// Non-repo-relative paths (parent-escaping, POSIX absolute, Windows drive-prefixed)
	// must NEVER match repo-relative custom globs.
	for _, outside := range []string{
		"../outside/file.md",
		"/abs/outside/file.md",
		"C:/outside/file.md",
		`C:\outside\file.md`,
	} {
		for _, g := range []string{"**/*.md", "**"} {
			if IsExcludedPath(outside, g) {
				t.Errorf("IsExcludedPath(%q, %q) = true, want false for non-repo-relative path", outside, g)
			}
		}
	}
}

func TestIsProductEdit(t *testing.T) {
	allowed := []string{
		"",
		".",
		"   ",
		"docs/spindle/control.toml",
		"docs/spindle/tasks/a/spec.md",
		"docs/spindle/tasks/a/task.toml",
		"docs/spindle/gates/g/gate.toml",
		"docs/spindle/closed/a.tsv",
		"./docs/spindle/parity.toml",
		`docs\spindle\tasks\a\spec.md`,
		".spindle/drafts/a/task.toml",
		".spindle/drafts/a/spec.md",
		".spindle/notes.md",
		".spindle/report.toml",
		`.\.spindle\drafts\a\spec.md`,
	}
	for _, p := range allowed {
		if IsProductEdit(p) {
			t.Errorf("IsProductEdit(%q) = true, want false", p)
		}
	}

	product := []string{
		"internal/nudge/tracker.go",
		"cmd/spindle/main.go",
		"go.mod",
		"README.md",
		"docs/architecture.md",
		"docs/spindle-extra/foo.md",
		".spindle-other/foo.go",
		"docs/spindle/../internal/nudge/tracker.go",
		".spindle/../cmd/spindle/main.go",
		`internal\nudge\tracker.go`,
	}
	for _, p := range product {
		if !IsProductEdit(p) {
			t.Errorf("IsProductEdit(%q) = false, want true", p)
		}
	}
}

func TestNormalizePathWithRepoRoot(t *testing.T) {
	root := t.TempDir()
	inSpindle := filepath.Join(root, "docs", "spindle", "tasks", "a", "spec.md")
	inProduct := filepath.Join(root, "internal", "app", "main.go")
	outside := filepath.Join(filepath.Dir(root), "other", "docs", "spindle", "spec.md")

	if got := NormalizePath(root, inSpindle); got != "docs/spindle/tasks/a/spec.md" {
		t.Errorf("NormalizePath(inSpindle) = %q, want docs/spindle/tasks/a/spec.md", got)
	}
	if !isExcludedPathWithRoot(root, inSpindle, nil) {
		t.Error("absolute path under repoRoot/docs/spindle should be excluded")
	}
	if isProductEditWithRoot(root, inSpindle) {
		t.Error("absolute path under repoRoot/docs/spindle should not be a product edit")
	}

	if got := NormalizePath(root, inProduct); got != "internal/app/main.go" {
		t.Errorf("NormalizePath(inProduct) = %q, want internal/app/main.go", got)
	}
	if isExcludedPathWithRoot(root, inProduct, nil) {
		t.Error("absolute product path should not be excluded")
	}
	if !isProductEditWithRoot(root, inProduct) {
		t.Error("absolute product path should be a product edit")
	}

	if isExcludedPathWithRoot(root, outside, nil) {
		t.Errorf("path outside repoRoot (%q) must not match docs/spindle exclusion", outside)
	}
	if isExcludedPathWithRoot(root, outside, []string{"**/*.md"}) {
		t.Errorf("path outside repoRoot (%q) must not match custom glob **/*.md", outside)
	}
	if isExcludedPathWithRoot(root, outside, []string{"**"}) {
		t.Errorf("path outside repoRoot (%q) must not match custom glob **", outside)
	}
	insideCustom := filepath.Join(root, "notes", "design.md")
	if !isExcludedPathWithRoot(root, insideCustom, []string{"**/*.md"}) {
		t.Errorf("path inside repoRoot (%q) should match custom glob **/*.md", insideCustom)
	}
}

func TestIsSpindleCommand(t *testing.T) {
	spindleCmds := []string{
		"spindle",
		"  spindle   status  ",
		"spindle status",
		"spindle status export-csv",
		"spindle task add .spindle/drafts/foo",
		"spindle task reply export-csv \"use a && b; | pipe\"",
		"spindle task reply export-csv 'literal $(cat big.go) and `uname`'",
		"spindle gate run --tier edited",
		"spindle gate add .spindle/drafts/gate-x",
		"/usr/local/bin/spindle status",
		"./spindle status",
		"bin/spindle.exe status",
		`'C:\tools\spindle.exe' status`,
		"C:/tools/spindle.exe status",
		`"spindle" status`,
		`'spindle' status`,
		"FOO=1 BAR=\"a b=c\" spindle status",
		"env spindle status",
		"env FOO=bar spindle status",
		"/usr/bin/env FOO=bar BAZ=\"a b\" spindle task add .spindle/drafts/foo",
		"A=1 env B=2 spindle status",
		"SPINDLE_DEBUG=1 spindle status 2>&1",
		"spindle status 2>/dev/null",
		"2>&1 spindle status",
		"spindle status # single-line comment",
		`spindle task block foo\ bar`,
	}
	for _, cmd := range spindleCmds {
		if !IsSpindleCommand(cmd) {
			t.Errorf("IsSpindleCommand(%q) = false, want true", cmd)
		}
	}

	nonSpindleCmds := []string{
		"",
		"   ",
		"FOO=bar",
		"env",
		"env FOO=bar",
		"env FOO=bar cat big.go",
		"env FOO=bar spindle status && cat big.go",
		`env -S "spindle && cat big.go"`,
		"env -C /tmp spindle status",
		"env -u FOO spindle status",
		"env -i spindle status",
		"cat docs/spindle/control.toml",
		"go test ./...",
		"git status",
		"spindle-helper status",
		"spindle_cli status",
		"spindle/ status",
		`spindle\ status`,
		`"FOO=1" spindle status`,
		// Compound and chained commands must NOT bypass counting.
		"spindle status && cat big.go",
		"spindle && cat big.go",
		"spindle status || cat big.go",
		"spindle status; cat big.go",
		"spindle status ; cat big.go",
		"spindle status | head -n 50",
		"spindle status &",
		"cat big.go && spindle status",
		"spindle status 2>&1 && cat big.go",
		"spindle status\ncat big.go",
		"spindle status\rcat big.go",
		"spindle status # comment\ncat big.go",
		// Command and process substitutions.
		"spindle status $(cat big.go)",
		`spindle status "$(cat big.go)"`,
		"spindle status `cat big.go`",
		`spindle status "` + "`cat big.go`" + `"`,
		"FOO=$(cat big.go) spindle status",
		"spindle status <(cat big.go)",
		"spindle status >(cat)",
		// Subshells and grouping.
		"(spindle status)",
		"{ spindle status; }",
		"{ spindle status }",
		// File redirections.
		"spindle status < big.go",
		"spindle status > out.txt",
		"spindle status >> out.txt",
		"spindle status 2>err.txt",
		"spindle status 2>&1extra",
		"foo2>&1 spindle status",
		// ANSI-C ($'...') and locale ($"...") quoting fail closed to prevent quote desync.
		`spindle $'\'' && cat big.go #'`,
		`spindle status $'a\nb'`,
		`spindle status $"foo"`,
		// Malformed quoting fails closed.
		"spindle status 'unclosed",
		`spindle status "unclosed`,
		`spindle status trailing\`,
		"spindle status 'line1\nline2'",
		"spindle status \"line1\nline2\"",
	}
	for _, cmd := range nonSpindleCmds {
		if IsSpindleCommand(cmd) {
			t.Errorf("IsSpindleCommand(%q) = true, want false", cmd)
		}
	}
}

func TestEstimateTokens(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		byteLen int
		want    int
	}{
		{"empty", "", 0, 0},
		{"negative byte hint", "", -100, 0},
		{"1 byte", "a", 0, 1},
		{"4 bytes", "abcd", 0, 1},
		{"5 bytes", "abcde", 0, 2},
		{"8 bytes", "abcdefgh", 0, 2},
		{"byte-only hint", "", 80000, 20000},
		{"byte-only hint remainder", "", 80001, 20001},
		{"preview with larger byte hint", "abc", 400, 100},
		{"text larger than byte hint", strings.Repeat("x", 40), 10, 10},
		{"non-ASCII UTF-8 3-byte chars", "日本語テスト", 0, 5}, // 18 UTF-8 bytes -> ceil(18/4) = 5
		{"non-ASCII UTF-8 4-byte emoji", "🚀🎉", 0, 2},     // 8 UTF-8 bytes -> ceil(8/4) = 2
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EstimateTokens(tc.text, tc.byteLen); got != tc.want {
				t.Errorf("EstimateTokens(%q, %d) = %d, want %d", tc.text, tc.byteLen, got, tc.want)
			}
		})
	}

	// Verify monotonicity across byte lengths.
	prev := 0
	for n := 0; n <= 512; n++ {
		got := EstimateTokens("", n)
		if got < prev {
			t.Fatalf("EstimateTokens not monotonic at %d: %d < %d", n, got, prev)
		}
		prev = got
	}
}

func TestShouldCountRead(t *testing.T) {
	tests := []struct {
		name string
		obs  Observation
		want bool
	}{
		{"product file read", Observation{Kind: ObsRead, Path: "internal/app/main.go", Bytes: 100}, true},
		{"unnamed read", Observation{Kind: ObsRead, Bytes: 100}, true},
		{"spec read excluded", Observation{Kind: ObsRead, Path: "docs/spindle/tasks/a/spec.md", Bytes: 100}, false},
		{"draft read excluded", Observation{Kind: ObsRead, Path: ".spindle/drafts/a/task.toml", Bytes: 100}, false},
		{"subagent read excluded", Observation{Kind: ObsRead, Path: "internal/app/main.go", Bytes: 100, IsSubagentResult: true}, false},
		{"non-spindle command counted", Observation{Kind: ObsCommand, Command: "go test ./...", Bytes: 100}, true},
		{"compound spindle command counted", Observation{Kind: ObsCommand, Command: "spindle status && cat big.go", Bytes: 100}, true},
		{"pure spindle command excluded", Observation{Kind: ObsCommand, Command: "spindle status", Bytes: 100}, false},
		{"subagent command excluded", Observation{Kind: ObsCommand, Command: "go test ./...", Bytes: 100, IsSubagentResult: true}, false},
		{"web page counted", Observation{Kind: ObsWeb, Bytes: 100}, true},
		{"subagent web excluded", Observation{Kind: ObsWeb, Bytes: 100, IsSubagentResult: true}, false},
		{"edit not counted as read", Observation{Kind: ObsEdit, Path: "internal/app/main.go", Bytes: 100}, false},
		{"delegate not counted as read", Observation{Kind: ObsDelegate, Bytes: 100}, false},
		{"user message not counted as read", Observation{Kind: ObsUserMessage, Bytes: 100}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldCountRead(tc.obs); got != tc.want {
				t.Errorf("ShouldCountRead(%+v) = %v, want %v", tc.obs, got, tc.want)
			}
		})
	}
}
