package plugin

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTempPlugin(t *testing.T, root, name, manifestTOML string, execFiles map[string]string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if manifestTOML != "" {
		if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(manifestTOML), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for rel, content := range execFiles {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadAndDiscover(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()

	// Valid plugins across two roots plus a README file and a hidden dir.
	writeTempPlugin(t, rootA, "zeta", `
name = "zeta"
version = "0.1.0"
api_version = 1
description = "Zeta plugin"
matches = ["**/*.alpha"]

[commands]
enrich = "bin/enrich"
`, map[string]string{"bin/enrich": "#!/bin/sh\necho '{}'\n"})

	writeTempPlugin(t, rootB, "alpha", `
name = "alpha"
version = "0.2.0"
api_version = 1
description = "Alpha plugin"
matches = ["docs/**"]
`, nil)

	if err := os.WriteFile(filepath.Join(rootA, "README.md"), []byte("docs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootA, ".hidden"), 0o755); err != nil {
		t.Fatal(err)
	}

	missingRoot := filepath.Join(t.TempDir(), "does-not-exist")
	plugins, problems, err := Discover(missingRoot, rootA, rootB)
	if err != nil {
		t.Fatalf("Discover error: %v", err)
	}
	if len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if len(plugins) != 2 {
		t.Fatalf("got %d plugins, want 2", len(plugins))
	}
	if plugins[0].Manifest.Name != "alpha" || plugins[1].Manifest.Name != "zeta" {
		t.Fatalf("plugins not sorted by name: %q, %q", plugins[0].Manifest.Name, plugins[1].Manifest.Name)
	}

	// Path selection
	gotDocs := Select(plugins, []string{"docs/guide.md"})
	if len(gotDocs) != 1 || gotDocs[0].Manifest.Name != "alpha" {
		t.Fatalf("Select(docs/guide.md) = %v, want [alpha]", gotDocs)
	}
	gotAlpha := Select(plugins, []string{"./sub/item.alpha"})
	if len(gotAlpha) != 1 || gotAlpha[0].Manifest.Name != "zeta" {
		t.Fatalf("Select(./sub/item.alpha) = %v, want [zeta]", gotAlpha)
	}
	if none := Select(plugins, []string{"unrelated.bin"}); len(none) != 0 {
		t.Fatalf("Select(unrelated.bin) = %v, want empty", none)
	}
}

func TestLoadRefusesSecurityAndFileViolations(t *testing.T) {
	t.Run("non-executable command", func(t *testing.T) {
		root := t.TempDir()
		dir := writeTempPlugin(t, root, "noexec", `
name = "noexec"
version = "0.1.0"
api_version = 1
description = "Non-executable command"
matches = ["**"]

[commands]
enrich = "bin/enrich"
`, nil)
		if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bin", "enrich"), []byte("#!/bin/sh\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, problems, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "not executable") {
			t.Fatalf("got problems %v, want not executable", problems)
		}
	})

	t.Run("symlink escape outside plugin folder", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "escape.sh")
		if err := os.WriteFile(outside, []byte("#!/bin/sh\necho '{}'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		dir := writeTempPlugin(t, root, "sym", `
name = "sym"
version = "0.1.0"
api_version = 1
description = "Symlink escape"
matches = ["**"]

[commands]
enrich = "bin/enrich"
`, nil)
		if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "bin", "enrich")); err != nil {
			t.Fatal(err)
		}
		_, problems, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "outside the plugin folder") {
			t.Fatalf("got problems %v, want symlink escape refusal", problems)
		}
	})

	t.Run("duplicate plugin across roots", func(t *testing.T) {
		rootA := t.TempDir()
		rootB := t.TempDir()
		manifest := `
name = "dup"
version = "0.1.0"
api_version = 1
description = "Duplicate"
matches = ["**"]
`
		writeTempPlugin(t, rootA, "dup", manifest, nil)
		writeTempPlugin(t, rootB, "dup", manifest, nil)

		plugins, problems, err := Discover(rootA, rootB)
		if err != nil {
			t.Fatal(err)
		}
		if len(plugins) != 1 {
			t.Fatalf("got %d loaded plugins, want 1", len(plugins))
		}
		if !slices.ContainsFunc(problems, func(p Problem) bool {
			return strings.Contains(p.Error(), "duplicate plugin")
		}) {
			t.Fatalf("expected duplicate plugin problem, got %v", problems)
		}
	})

	t.Run("symlinked plugin.toml outside plugin folder refused", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "plugin.toml")
		manifest := `
name = "sym-manifest"
version = "0.1.0"
api_version = 1
description = "Escaped manifest"
matches = ["**"]
`
		if err := os.WriteFile(outside, []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "sym-manifest")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, ManifestFile)); err != nil {
			t.Fatal(err)
		}
		_, problems, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "outside the plugin folder") {
			t.Fatalf("expected manifest symlink escape refusal, got %v", problems)
		}
	})

	t.Run("dangling symlink in plugins root recorded as problem without aborting discovery", func(t *testing.T) {
		root := t.TempDir()
		writeTempPlugin(t, root, "good", `
name = "good"
version = "0.1.0"
api_version = 1
description = "Good plugin"
matches = ["**"]
`, nil)
		if err := os.Symlink(filepath.Join(root, "missing-target"), filepath.Join(root, "broken-link")); err != nil {
			t.Fatal(err)
		}
		plugins, problems, err := Discover(root)
		if err != nil {
			t.Fatalf("Discover aborted on dangling symlink: %v", err)
		}
		if len(plugins) != 1 || plugins[0].Manifest.Name != "good" {
			t.Fatalf("expected healthy plugin to load, got %+v", plugins)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "broken symlink") {
			t.Fatalf("expected broken symlink problem, got %v", problems)
		}
	})

	t.Run("stray folder without plugin.toml", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "stray"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, problems, err := Discover(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "is missing") {
			t.Fatalf("expected missing plugin.toml problem, got %v", problems)
		}
	})

	t.Run("declared skill file valid, missing, and symlink escape", func(t *testing.T) {
		root := t.TempDir()
		// Valid regular skill file (non-executable is allowed).
		validDir := writeTempPlugin(t, root, "good-skills", `
name = "good-skills"
version = "0.1.0"
api_version = 1
description = "Plugin with valid skill"
matches = ["**"]

[[skills]]
name = "guide"
path = "skills/guide.md"
description = "Brainstorming guide"
when = ["brainstorming"]
`, nil)
		if err := os.MkdirAll(filepath.Join(validDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(validDir, "skills", "guide.md"), []byte("# Guide\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		p, problems, err := Load(validDir)
		if err != nil || len(problems) > 0 || len(p.Manifest.Skills) != 1 {
			t.Fatalf("valid skill Load: p=%+v problems=%v err=%v", p, problems, err)
		}

		// Missing skill file refused.
		missingDir := writeTempPlugin(t, root, "missing-skill", `
name = "missing-skill"
version = "0.1.0"
api_version = 1
description = "Missing skill file"
matches = ["**"]

[[skills]]
name = "missing"
path = "skills/missing.md"
description = "Missing"
when = ["planning"]
`, nil)
		_, problems, err = Load(missingDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "does not exist") {
			t.Fatalf("missing skill problems = %v, want does not exist", problems)
		}

		// Symlinked skill file pointing outside plugin folder refused.
		outside := filepath.Join(t.TempDir(), "escape.md")
		if err := os.WriteFile(outside, []byte("# Outside\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		symDir := writeTempPlugin(t, root, "sym-skill", `
name = "sym-skill"
version = "0.1.0"
api_version = 1
description = "Escaped skill symlink"
matches = ["**"]

[[skills]]
name = "escaped"
path = "skills/escaped.md"
description = "Escaped"
when = ["reviewing"]
`, nil)
		if err := os.MkdirAll(filepath.Join(symDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(symDir, "skills", "escaped.md")); err != nil {
			t.Fatal(err)
		}
		_, problems, err = Load(symDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "outside the plugin folder") {
			t.Fatalf("escaped skill symlink problems = %v, want outside the plugin folder", problems)
		}

		// Non-regular skill path (directory at skills/dir-skill.md) refused.
		dirSkillRoot := writeTempPlugin(t, root, "dir-skill", `
name = "dir-skill"
version = "0.1.0"
api_version = 1
description = "Directory instead of regular skill file"
matches = ["**"]

[[skills]]
name = "not-a-file"
path = "skills/dir-skill.md"
description = "Points to a directory"
when = ["brainstorming"]
`, nil)
		if err := os.MkdirAll(filepath.Join(dirSkillRoot, "skills", "dir-skill.md"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, problems, err = Load(dirSkillRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "not a regular file") {
			t.Fatalf("non-regular skill file problems = %v, want not a regular file", problems)
		}
	})
}

func TestDiscoverSinglePluginDir(t *testing.T) {
	t.Run("direct single plugin directory loads without scanning subdirs", func(t *testing.T) {
		parent := t.TempDir()
		singleDir := writeTempPlugin(t, parent, "solo", `
name = "solo"
version = "0.1.0"
api_version = 1
description = "Solo plugin"
matches = ["**/*.go"]

[commands]
enrich = "bin/enrich"
`, map[string]string{"bin/enrich": "#!/bin/sh\necho '{}'\n"})

		// Add a stray subdir (like skills/) and even a nested plugin subdir
		// to verify Discover does not scan subdirectories of a single plugin dir.
		if err := os.MkdirAll(filepath.Join(singleDir, "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTempPlugin(t, singleDir, "nested", `
name = "nested"
version = "0.1.0"
api_version = 1
description = "Nested plugin should be ignored"
matches = ["**"]
`, nil)

		plugins, problems, err := Discover(singleDir)
		if err != nil {
			t.Fatalf("Discover(singleDir) error: %v", err)
		}
		if len(problems) > 0 {
			t.Fatalf("Discover(singleDir) unexpected problems: %v", problems)
		}
		if len(plugins) != 1 || plugins[0].Manifest.Name != "solo" {
			t.Fatalf("got plugins %+v, want [solo]", plugins)
		}
	})

	t.Run("mixed parent dir, single plugin dir, and missing root sorted by name", func(t *testing.T) {
		parentDir := t.TempDir()
		writeTempPlugin(t, parentDir, "zeta", `
name = "zeta"
version = "0.1.0"
api_version = 1
description = "Zeta plugin"
matches = ["**/*.go"]
`, nil)
		writeTempPlugin(t, parentDir, "beta", `
name = "beta"
version = "0.1.0"
api_version = 1
description = "Beta plugin"
matches = ["**/*.md"]
`, nil)

		singleParent := t.TempDir()
		singleDir := writeTempPlugin(t, singleParent, "alpha", `
name = "alpha"
version = "0.1.0"
api_version = 1
description = "Alpha plugin"
matches = ["**/*.toml"]
`, nil)

		missingRoot := filepath.Join(t.TempDir(), "does-not-exist")
		plugins, problems, err := Discover(parentDir, missingRoot, singleDir)
		if err != nil {
			t.Fatalf("Discover error: %v", err)
		}
		if len(problems) > 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if len(plugins) != 3 {
			t.Fatalf("got %d plugins, want 3", len(plugins))
		}
		got := []string{plugins[0].Manifest.Name, plugins[1].Manifest.Name, plugins[2].Manifest.Name}
		want := []string{"alpha", "beta", "zeta"}
		if !slices.Equal(got, want) {
			t.Fatalf("got order %v, want %v", got, want)
		}
	})

	t.Run("duplicate plugin across parent dir and direct single plugin dir", func(t *testing.T) {
		manifest := `
name = "dup"
version = "0.1.0"
api_version = 1
description = "Duplicate"
matches = ["**"]
`
		parentDir := t.TempDir()
		writeTempPlugin(t, parentDir, "dup", manifest, nil)

		singleParent := t.TempDir()
		singleDir := writeTempPlugin(t, singleParent, "dup", manifest, nil)

		plugins, problems, err := Discover(parentDir, singleDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(plugins) != 1 || plugins[0].Manifest.Name != "dup" {
			t.Fatalf("got %d plugins, want 1", len(plugins))
		}
		if !slices.ContainsFunc(problems, func(p Problem) bool {
			return strings.Contains(p.Error(), "duplicate plugin")
		}) {
			t.Fatalf("expected duplicate plugin problem, got %v", problems)
		}
	})

	t.Run("symlink containment enforced on direct single plugin dir", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "plugin.toml")
		manifest := `
name = "escaped"
version = "0.1.0"
api_version = 1
description = "Escaped manifest"
matches = ["**"]
`
		if err := os.WriteFile(outside, []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		singleDir := filepath.Join(t.TempDir(), "escaped")
		if err := os.MkdirAll(singleDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(singleDir, ManifestFile)); err != nil {
			t.Fatal(err)
		}

		plugins, problems, err := Discover(singleDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(plugins) != 0 {
			t.Fatalf("expected 0 loaded plugins, got %+v", plugins)
		}
		if len(problems) == 0 || !strings.Contains(joinProblems(problems), "outside the plugin folder") {
			t.Fatalf("expected symlink containment refusal, got %v", problems)
		}
	})
}
