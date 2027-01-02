package plugin

import (
	"cmp"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/tomlread"
)

// Plugin is a validated plugin folder loaded from disk.
type Plugin struct {
	// Dir is the absolute, symlink-resolved directory containing plugin.toml.
	Dir      string
	Manifest Manifest
}

// MatchesPath reports whether repoRelPath matches any glob in the plugin's
// manifest. Paths are normalized to slash-separated repo-relative paths.
func (p Plugin) MatchesPath(repoRelPath string) bool {
	normalized := normalizeRepoPath(repoRelPath)
	if normalized == "" {
		return false
	}
	for _, pattern := range p.Manifest.Matches {
		if glob.Match(pattern, normalized) {
			return true
		}
	}
	return false
}

// MatchesAny reports whether at least one path in paths matches the plugin.
func (p Plugin) MatchesAny(paths []string) bool {
	for _, item := range paths {
		if p.MatchesPath(item) {
			return true
		}
	}
	return false
}

// CommandPath resolves the absolute executable path for kind inside the plugin
// folder. ok is false when the plugin does not declare that command.
func (p Plugin) CommandPath(kind CommandKind) (string, bool) {
	rel := p.Manifest.Commands.Path(kind)
	if rel == "" {
		return "", false
	}
	return filepath.Join(p.Dir, filepath.FromSlash(rel)), true
}

// Load reads and validates a single plugin directory on disk.
// I/O errors reading the directory or manifest file are returned via err;
// schema, path, and command-containment errors are returned in problems.
func Load(dir string) (Plugin, []Problem, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return Plugin{}, nil, err
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return Plugin{}, nil, err
	}
	if !info.IsDir() {
		c := &tomlread.File{Name: absDir}
		c.Refuse("dir", "is not a directory", "point to a plugin folder containing "+ManifestFile)
		return Plugin{}, c.Problems, nil
	}
	resolvedDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return Plugin{}, nil, err
	}

	manifestPath := filepath.Join(resolvedDir, ManifestFile)
	resolvedManifest, err := filepath.EvalSymlinks(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			c := &tomlread.File{Name: manifestPath}
			c.Refuse("file", "is missing", "add "+ManifestFile+" to the plugin folder")
			return Plugin{}, c.Problems, nil
		}
		return Plugin{}, nil, err
	}
	if !withinDir(resolvedDir, resolvedManifest) {
		c := &tomlread.File{Name: manifestPath}
		c.Refuse("file", ManifestFile+" resolves outside the plugin folder", "keep "+ManifestFile+" inside the plugin folder")
		return Plugin{}, c.Problems, nil
	}
	manifestInfo, err := os.Stat(resolvedManifest)
	if err != nil {
		return Plugin{}, nil, err
	}
	if !manifestInfo.Mode().IsRegular() {
		c := &tomlread.File{Name: manifestPath}
		c.Refuse("file", ManifestFile+" is not a regular file", "replace it with a regular "+ManifestFile+" file")
		return Plugin{}, c.Problems, nil
	}
	data, err := os.ReadFile(resolvedManifest)
	if err != nil {
		return Plugin{}, nil, err
	}

	folderName := filepath.Base(absDir)
	manifest, problems := ParseManifestForFolder(folderName, manifestPath, data)
	if len(problems) > 0 {
		return Plugin{}, problems, nil
	}

	cmdChecks := &tomlread.File{Name: manifestPath}
	for _, kind := range []CommandKind{CommandEnrich, CommandAffected, CommandProposeFastTiers, CommandAdmit} {
		rel := manifest.Commands.Path(kind)
		if rel == "" {
			continue
		}
		validateCommandFile(cmdChecks, resolvedDir, formatTOMLKey("commands", string(kind)), rel)
	}
	for i, sk := range manifest.Skills {
		validateSkillFile(cmdChecks, resolvedDir, fmt.Sprintf("skills[%d].path", i), sk.Path)
	}
	if len(cmdChecks.Problems) > 0 {
		return Plugin{}, cmdChecks.Problems, nil
	}

	return Plugin{
		Dir:      resolvedDir,
		Manifest: manifest,
	}, nil, nil
}

// Discover scans one or more plugin root directories. Each existing root may
// be either a direct single plugin directory containing plugin.toml or a parent
// directory of plugin subdirectories. Missing roots are skipped cleanly. Stray
// non-hidden subdirectories without plugin.toml and duplicate plugin names are
// reported as problems. Returned plugins are sorted by Manifest.Name.
func Discover(roots ...string) ([]Plugin, []Problem, error) {
	var (
		plugins  []Plugin
		problems []Problem
	)
	seen := map[string]string{}

	loadOne := func(dir string) error {
		p, pProblems, err := Load(dir)
		if err != nil {
			return err
		}
		if len(pProblems) > 0 {
			problems = append(problems, pProblems...)
			return nil
		}
		if prev, dup := seen[p.Manifest.Name]; dup {
			c := &tomlread.File{Name: filepath.Join(dir, ManifestFile)}
			c.Refuse("name", fmt.Sprintf("duplicate plugin %q (already loaded from %s)", p.Manifest.Name, prev), "keep only one plugin with this name")
			problems = append(problems, c.Problems...)
			return nil
		}
		seen[p.Manifest.Name] = p.Dir
		plugins = append(plugins, p)
		return nil
	}

	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, ManifestFile)); err == nil {
			if err := loadOne(root); err != nil {
				return nil, nil, err
			}
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			full := filepath.Join(root, name)
			info, err := os.Stat(full)
			if err != nil {
				if linfo, lerr := os.Lstat(full); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
					c := &tomlread.File{Name: full}
					c.Refuse("symlink", fmt.Sprintf("is a broken symlink: %v", err), "fix or remove the symlink")
					problems = append(problems, c.Problems...)
					continue
				}
				return nil, nil, err
			}
			if !info.IsDir() {
				continue
			}
			if err := loadOne(full); err != nil {
				return nil, nil, err
			}
		}
	}

	slices.SortFunc(plugins, func(a, b Plugin) int {
		return cmp.Compare(a.Manifest.Name, b.Manifest.Name)
	})
	return plugins, problems, nil
}

// Select returns the subset of plugins whose matches globs match at least one
// path in paths, preserving deterministic name order.
func Select(plugins []Plugin, paths []string) []Plugin {
	if len(plugins) == 0 || len(paths) == 0 {
		return nil
	}
	var matched []Plugin
	for _, p := range plugins {
		if p.MatchesAny(paths) {
			matched = append(matched, p)
		}
	}
	slices.SortFunc(matched, func(a, b Plugin) int {
		return cmp.Compare(a.Manifest.Name, b.Manifest.Name)
	})
	return matched
}

func validateCommandFile(c *tomlread.File, pluginDir, key, rel string) {
	candidate := filepath.Join(pluginDir, filepath.FromSlash(rel))
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if os.IsNotExist(err) {
			c.Refuse(key, fmt.Sprintf("command %q does not exist", rel), "add the executable inside the plugin folder")
			return
		}
		c.Refuse(key, fmt.Sprintf("command %q cannot be resolved: %v", rel, err), "fix the path or permissions")
		return
	}
	if !withinDir(pluginDir, resolved) {
		c.Refuse(key, fmt.Sprintf("command %q resolves outside the plugin folder", rel), "keep plugin executables inside the plugin folder")
		return
	}
	info, err := os.Stat(resolved)
	if err != nil {
		c.Refuse(key, fmt.Sprintf("command %q cannot be inspected: %v", rel, err), "fix permissions")
		return
	}
	if !info.Mode().IsRegular() {
		c.Refuse(key, fmt.Sprintf("command %q is not a regular file", rel), "point to an executable file")
		return
	}
	if info.Mode().Perm()&0o111 == 0 {
		c.Refuse(key, fmt.Sprintf("command %q is not executable", rel), "mark the file executable (chmod +x)")
	}
}

func withinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func normalizeRepoPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, `\`, "/")
	p = strings.TrimPrefix(p, "./")
	p = path.Clean(p)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return ""
	}
	return p
}
