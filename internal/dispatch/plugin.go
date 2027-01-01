package dispatch

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/plugin"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

const (
	maxPluginEnrichCacheEntries = 128
	maxPluginSkillEmbedBytes    = 8192
	maxPluginGuidanceBytes      = 32768
	maxBuilderGuidancePaths     = 256
)

type pluginEnrichKey struct {
	commit       string
	dirs         string
	fingerprint  string
	capabilities string
	paths        string
}

type cachedPluginEnrich struct {
	result         plugin.EnrichResult
	pluginDirs     map[string]string
	pluginRequires map[string][]string
	matchedPlugins []plugin.Plugin
	expiresAt      time.Time
}

type reviewCapability struct {
	Name      string
	Tool      string
	Plugins   []string
	Questions []string
}

type reviewSkill struct {
	Plugin      string
	Name        string
	Path        string
	Description string
}

func canonicalCapabilitiesKey(caps map[string]string) string {
	if len(caps) == 0 {
		return ""
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(caps)) {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(caps[k])
		b.WriteByte('\x00')
	}
	return b.String()
}

// pluginEnrichCache caches deterministic plugin enrich outputs per immutable
// (commit, dirs, fingerprint, paths) tuple so repeated serve passes never
// re-spawn plugins. Error/warning/empty results are cached with a bounded
// backoff TTL so broken or timing-out plugins never block serve's main loop.
type pluginEnrichCache struct {
	mu    sync.Mutex
	byKey map[pluginEnrichKey]cachedPluginEnrich
	order []pluginEnrichKey
}

func newPluginEnrichCache() *pluginEnrichCache {
	return &pluginEnrichCache{byKey: map[pluginEnrichKey]cachedPluginEnrich{}}
}

func pluginRunner(cfg PluginsConfig) plugin.Runner {
	return plugin.Runner{
		Timeout:           cfg.Timeout,
		FastTierThreshold: cfg.FastTierThreshold,
	}
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// resolvePluginDirs resolves configured plugin root directories against
// primaryBase (and optionally fallbackBase for relative paths missing or not a
// directory under primaryBase), deduplicating canonical symlink-resolved paths.
func resolvePluginDirs(primaryBase, fallbackBase string, dirs []string) []string {
	if len(dirs) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, raw := range dirs {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		var resolved string
		if filepath.IsAbs(raw) {
			resolved = filepath.Clean(raw)
		} else {
			rel := filepath.FromSlash(raw)
			resolved = filepath.Join(primaryBase, rel)
			if fallbackBase != "" && fallbackBase != primaryBase && !isDir(resolved) {
				alt := filepath.Join(fallbackBase, rel)
				if isDir(alt) {
					resolved = alt
				}
			}
		}
		canon := realPath(resolved)
		if !seen[canon] {
			seen[canon] = true
			out = append(out, resolved)
		}
	}
	return out
}

// inRepoPluginGlobs returns repository-relative globs covering any configured
// plugin directories that lie inside mainDir, so builder branches cannot edit
// host-executed plugin definitions/scripts without human approval.
func inRepoPluginGlobs(mainDir string, cfg PluginsConfig) []string {
	if len(cfg.Dirs) == 0 || mainDir == "" {
		return nil
	}
	mainReal := realPath(mainDir)
	var out []string
	seen := map[string]bool{}
	for _, raw := range cfg.Dirs {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		var resolved string
		if filepath.IsAbs(raw) {
			resolved = filepath.Clean(raw)
		} else {
			resolved = filepath.Join(mainDir, filepath.FromSlash(raw))
		}
		dirReal := realPath(resolved)
		if !pathWithin(dirReal, mainReal) {
			continue
		}
		rel, err := filepath.Rel(mainReal, dirReal)
		if err != nil {
			continue
		}
		relSlash := filepath.ToSlash(rel)
		pattern := relSlash + "/**"
		if relSlash == "." {
			pattern = "**"
		}
		if !seen[pattern] {
			seen[pattern] = true
			out = append(out, pattern)
		}
	}
	return out
}

// pluginDirsFingerprint computes a lightweight, zero-subprocess fingerprint
// of configured plugin directories (manifests and command files) so edits to
// external plugin directories invalidate cached enrichment promptly.
func pluginDirsFingerprint(roots []string) string {
	h := sha256.New()
	for _, root := range roots {
		fmt.Fprintf(h, "root:%s\n", root)
		info, err := os.Stat(root)
		if err != nil {
			fmt.Fprintf(h, "err:%v\n", err)
			continue
		}
		if !info.IsDir() {
			fmt.Fprintf(h, "nondir:%d:%d\n", info.Size(), info.ModTime().UnixNano())
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			fmt.Fprintf(h, "readdir:%v\n", err)
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			plugDir := filepath.Join(root, name)
			pinfo, serr := os.Stat(plugDir)
			if serr != nil || !pinfo.IsDir() {
				fmt.Fprintf(h, "entry:%s:%v\n", name, serr)
				continue
			}
			manifestPath := filepath.Join(plugDir, plugin.ManifestFile)
			if minfo, merr := os.Stat(manifestPath); merr == nil {
				fmt.Fprintf(h, "m:%s:%d:%d\n", name, minfo.Size(), minfo.ModTime().UnixNano())
			} else {
				fmt.Fprintf(h, "m:%s:err:%v\n", name, merr)
			}
			// Stat files inside bin/ or top-level scripts (depth <= 2) so script edits invalidate cache.
			if subEntries, rerr := os.ReadDir(plugDir); rerr == nil {
				for _, sub := range subEntries {
					if strings.HasPrefix(sub.Name(), ".") || sub.Name() == plugin.ManifestFile {
						continue
					}
					subPath := filepath.Join(plugDir, sub.Name())
					sinfo, sterr := os.Stat(subPath)
					if sterr != nil {
						continue
					}
					if !sinfo.IsDir() {
						fmt.Fprintf(h, "f:%s/%s:%d:%d:%v\n", name, sub.Name(), sinfo.Size(), sinfo.ModTime().UnixNano(), sinfo.Mode().Perm())
						continue
					}
					if nested, nerr := os.ReadDir(subPath); nerr == nil {
						for _, nf := range nested {
							if strings.HasPrefix(nf.Name(), ".") {
								continue
							}
							if nfinfo, nserr := os.Stat(filepath.Join(subPath, nf.Name())); nserr == nil {
								fmt.Fprintf(h, "f:%s/%s/%s:%d:%d:%v\n", name, sub.Name(), nf.Name(), nfinfo.Size(), nfinfo.ModTime().UnixNano(), nfinfo.Mode().Perm())
							}
						}
					}
				}
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ActivePluginSkill describes one stage-matched skill declared by a repository
// plugin in plugin.toml.
type ActivePluginSkill struct {
	Name        string
	Path        string
	Description string
	When        []plugin.WorkflowStage
}

// ActivePlugin summarizes a discovered repository plugin and its declared
// skills matching the requested workflow stages. Discovery is pure filesystem
// I/O (zero subprocesses) and fails open on any error.
type ActivePlugin struct {
	Name        string
	Description string
	Matches     []string
	Skills      []ActivePluginSkill
}

// ActivePluginsForStages reads [plugins].dirs from .spindle.toml (preferring
// the active checkout root, falling back to the main checkout root), discovers
// valid plugins, and returns those that declare at least one skill matching any
// of stages. Skill paths inside the active repository root are formatted as
// repo-relative slash paths; paths outside fall back to absolute slash paths.
// Results are deterministically sorted by plugin name (skills keep declaration
// order). Returns nil with zero subprocesses when no plugin directories are
// configured, no skills match, or on any read/parse error.
func (r *Repo) ActivePluginsForStages(stages ...plugin.WorkflowStage) []ActivePlugin {
	if r == nil || len(stages) == 0 {
		return nil
	}
	var data []byte
	for _, root := range []string{r.here, r.main} {
		if root == "" {
			continue
		}
		if raw, err := os.ReadFile(filepath.Join(root, controlFile)); err == nil {
			data = raw
			break
		}
	}
	if len(data) == 0 {
		return nil
	}
	dirs := parsePluginDirs(data)
	if len(dirs) == 0 {
		return nil
	}
	plugins, _ := r.discoverPlugins(r.here, r.main, PluginsConfig{Dirs: dirs})
	if len(plugins) == 0 {
		return nil
	}
	repoReal := realPath(cmp.Or(r.here, r.main))
	var out []ActivePlugin
	for _, p := range plugins {
		matched := p.Manifest.SkillsForStage(stages...)
		if len(matched) == 0 {
			continue
		}
		var skills []ActivePluginSkill
		for _, sk := range matched {
			display, ok := resolveDeclaredSkillDisplayPath(p.Dir, sk.Path, repoReal)
			if !ok {
				continue
			}
			skills = append(skills, ActivePluginSkill{
				Name:        sk.Name,
				Path:        display,
				Description: sk.Description,
				When:        slices.Clone(sk.When),
			})
		}
		if len(skills) == 0 {
			continue
		}
		out = append(out, ActivePlugin{
			Name:        p.Manifest.Name,
			Description: p.Manifest.Description,
			Matches:     slices.Clone(p.Manifest.Matches),
			Skills:      skills,
		})
	}
	return out
}

func resolveDeclaredSkillDisplayPath(pluginDir, relPath, repoReal string) (string, bool) {
	full := filepath.Join(pluginDir, filepath.FromSlash(relPath))
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil || !pathWithin(resolved, pluginDir) {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	display := filepath.ToSlash(resolved)
	if repoReal != "" && pathWithin(resolved, repoReal) {
		if rel, err := filepath.Rel(repoReal, resolved); err == nil {
			display = filepath.ToSlash(rel)
		}
	}
	return display, true
}

// discoverPlugins discovers valid plugins under cfg.Dirs per root without
// panicking or letting one unreadable/non-directory root abort discovery for
// remaining valid roots. Manifest and root errors are isolated into warnings.
func (r *Repo) discoverPlugins(primaryBase, fallbackBase string, cfg PluginsConfig) ([]plugin.Plugin, []string) {
	if len(cfg.Dirs) == 0 {
		return nil, nil
	}
	roots := resolvePluginDirs(primaryBase, fallbackBase, cfg.Dirs)
	if len(roots) == 0 {
		return nil, nil
	}
	var (
		plugins []plugin.Plugin
		warns   []string
	)
	seenNames := map[string]string{}
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			warns = append(warns, fmt.Sprintf("plugin directory %q cannot be read: %v", root, err))
			continue
		}
		if !info.IsDir() {
			warns = append(warns, fmt.Sprintf("plugin directory %q is not a directory", root))
			continue
		}
		found, problems, err := plugin.Discover(root)
		if err != nil {
			warns = append(warns, fmt.Sprintf("plugin discovery failed in %q: %v", root, err))
			continue
		}
		for _, p := range problems {
			warns = append(warns, "plugin manifest problem: "+p.Error())
		}
		for _, p := range found {
			if prev, dup := seenNames[p.Manifest.Name]; dup {
				warns = append(warns, fmt.Sprintf("duplicate plugin %q in %s (already loaded from %s)", p.Manifest.Name, p.Dir, prev))
				continue
			}
			seenNames[p.Manifest.Name] = p.Dir
			plugins = append(plugins, p)
		}
	}
	slices.SortFunc(plugins, func(a, b plugin.Plugin) int {
		return cmp.Compare(a.Manifest.Name, b.Manifest.Name)
	})
	return plugins, warns
}

func normalizePluginPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(strings.ReplaceAll(p, `\`, "/"))
		p = strings.TrimPrefix(p, "./")
		if p == "" || p == "." || trunk.TaskFile(p) {
			continue
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func matchesAnyGlob(globs, paths []string) bool {
	for _, p := range paths {
		if trunk.TaskFile(p) {
			continue
		}
		for _, g := range globs {
			if task.Matches(g, p) {
				return true
			}
		}
	}
	return false
}

func (r *Repo) pluginEnrichBackoff() time.Duration {
	if r.Limits.Server > 0 {
		return r.Limits.Server
	}
	return time.Minute
}

func (r *Repo) putPluginEnrichCache(key pluginEnrichKey, entry cachedPluginEnrich) {
	if r.pluginEnrichCache == nil {
		return
	}
	r.pluginEnrichCache.mu.Lock()
	if _, exists := r.pluginEnrichCache.byKey[key]; !exists {
		if len(r.pluginEnrichCache.order) >= maxPluginEnrichCacheEntries {
			evict := r.pluginEnrichCache.order[0]
			r.pluginEnrichCache.order = r.pluginEnrichCache.order[1:]
			delete(r.pluginEnrichCache.byKey, evict)
		}
		r.pluginEnrichCache.order = append(r.pluginEnrichCache.order, key)
	}
	r.pluginEnrichCache.byKey[key] = entry
	r.pluginEnrichCache.mu.Unlock()
}

// enrichForPaths invokes matching plugins' enrich commands for paths and
// caches the result per (commit, configured dirs, dir fingerprint,
// capabilities, normalized paths). Empty discovery, execution errors, and
// warning outcomes are cached with a bounded backoff TTL so broken/timing-out
// plugins never block serve's main loop on every pass. Returns immediately
// with zero overhead when no plugin directories are configured.
func (r *Repo) enrichForPaths(ctx context.Context, v *view, paths []string) (plugin.EnrichResult, map[string]string, map[string][]string, []plugin.Plugin) {
	if v == nil || len(v.control.Plugins.Dirs) == 0 {
		return plugin.EnrichResult{}, nil, nil, nil
	}
	normPaths := normalizePluginPaths(paths)
	if len(normPaths) == 0 {
		return plugin.EnrichResult{}, nil, nil, nil
	}
	roots := resolvePluginDirs(r.main, "", v.control.Plugins.Dirs)
	if len(roots) == 0 {
		return plugin.EnrichResult{}, nil, nil, nil
	}
	now := r.Now()
	key := pluginEnrichKey{
		commit:       v.Commit,
		dirs:         strings.Join(v.control.Plugins.Dirs, "\x00"),
		fingerprint:  pluginDirsFingerprint(roots),
		capabilities: canonicalCapabilitiesKey(v.control.Capabilities),
		paths:        strings.Join(normPaths, "\x00"),
	}
	if r.pluginEnrichCache != nil {
		r.pluginEnrichCache.mu.Lock()
		if cached, ok := r.pluginEnrichCache.byKey[key]; ok {
			if cached.expiresAt.IsZero() || now.Before(cached.expiresAt) {
				r.pluginEnrichCache.mu.Unlock()
				return cached.result, cached.pluginDirs, cached.pluginRequires, cached.matchedPlugins
			}
		}
		r.pluginEnrichCache.mu.Unlock()
	}

	plugins, warns := r.discoverPlugins(r.main, "", v.control.Plugins)
	for _, w := range warns {
		r.Log(w)
	}
	if len(plugins) == 0 {
		entry := cachedPluginEnrich{}
		if len(warns) > 0 {
			entry.expiresAt = now.Add(r.pluginEnrichBackoff())
		}
		r.putPluginEnrichCache(key, entry)
		return plugin.EnrichResult{}, nil, nil, nil
	}
	matchedPlugins := plugin.Select(plugins, normPaths)
	pluginDirs := make(map[string]string, len(plugins))
	pluginRequires := make(map[string][]string, len(plugins))
	for _, p := range plugins {
		pluginDirs[p.Manifest.Name] = p.Dir
		if len(p.Manifest.Requires) > 0 {
			pluginRequires[p.Manifest.Name] = slices.Clone(p.Manifest.Requires)
		}
	}

	res, err := pluginRunner(v.control.Plugins).Enrich(ctx, plugins, plugin.EnrichRequest{
		RepoRoot:     r.main,
		ChangedPaths: normPaths,
		Capabilities: v.control.Capabilities,
	})
	if err != nil {
		r.Log(fmt.Sprintf("plugin enrich failed: %v", err))
		r.putPluginEnrichCache(key, cachedPluginEnrich{
			pluginDirs:     pluginDirs,
			pluginRequires: pluginRequires,
			matchedPlugins: matchedPlugins,
			expiresAt:      now.Add(r.pluginEnrichBackoff()),
		})
		return plugin.EnrichResult{}, pluginDirs, pluginRequires, matchedPlugins
	}
	for _, w := range res.Warnings {
		r.Log(w.String())
	}

	entry := cachedPluginEnrich{
		result:         res,
		pluginDirs:     pluginDirs,
		pluginRequires: pluginRequires,
		matchedPlugins: matchedPlugins,
	}
	if len(res.Warnings) > 0 || len(warns) > 0 {
		entry.expiresAt = now.Add(r.pluginEnrichBackoff())
	}
	r.putPluginEnrichCache(key, entry)
	return res, pluginDirs, pluginRequires, matchedPlugins
}

// missingPluginCapabilities inspects discovered plugin manifests (without
// spawning any plugin subprocesses) and returns actionable warnings for any
// required capability that has no binding under [capabilities] in .spindle.toml.
func (r *Repo) missingPluginCapabilities(v *view) []string {
	if v == nil || len(v.control.Plugins.Dirs) == 0 {
		return nil
	}
	plugins, _ := r.discoverPlugins(r.main, "", v.control.Plugins)
	if len(plugins) == 0 {
		return nil
	}
	byCap := map[string][]string{}
	for _, p := range plugins {
		for _, capName := range p.Manifest.Requires {
			if strings.TrimSpace(v.control.Capabilities[capName]) == "" {
				byCap[capName] = append(byCap[capName], p.Manifest.Name)
			}
		}
	}
	if len(byCap) == 0 {
		return nil
	}
	var out []string
	for _, capName := range slices.Sorted(maps.Keys(byCap)) {
		names := byCap[capName]
		slices.Sort(names)
		names = slices.Compact(names)
		if len(names) == 1 {
			out = append(out, fmt.Sprintf("plugin %q requires capability %q (bind %s = \"<tool>\" under [capabilities] in %s)", names[0], capName, capName, controlFile))
			continue
		}
		quoted := make([]string, len(names))
		for i, n := range names {
			quoted[i] = fmt.Sprintf("%q", n)
		}
		out = append(out, fmt.Sprintf("plugins %s require capability %q (bind %s = \"<tool>\" under [capabilities] in %s)", strings.Join(quoted, ", "), capName, capName, controlFile))
	}
	return out
}

// pluginReviewContext collects path-matched review questions, required or
// question-tagged capabilities, and StageReviewing declared skills from
// configured plugins in a single enrichForPaths pass so end review can fold
// capability checks and review skills without duplicate discovery.
func (r *Repo) pluginReviewContext(ctx context.Context, v *view, changedPaths []string) ([]task.Question, []reviewCapability, []reviewSkill) {
	if v == nil || len(v.control.Plugins.Dirs) == 0 || len(changedPaths) == 0 {
		return nil, nil, nil
	}
	normPaths := normalizePluginPaths(changedPaths)
	if len(normPaths) == 0 {
		return nil, nil, nil
	}
	res, _, pluginRequires, matched := r.enrichForPaths(ctx, v, normPaths)

	var reviewSkills []reviewSkill
	for _, p := range matched {
		for _, sk := range p.Manifest.SkillsForStage(plugin.StageReviewing) {
			reviewSkills = append(reviewSkills, reviewSkill{
				Plugin:      p.Manifest.Name,
				Name:        sk.Name,
				Path:        filepath.ToSlash(filepath.Join(p.Dir, filepath.FromSlash(sk.Path))),
				Description: sk.Description,
			})
		}
	}

	byCap := map[string]*reviewCapability{}
	ensureCap := func(capName string) *reviewCapability {
		c, ok := byCap[capName]
		if !ok {
			c = &reviewCapability{
				Name: capName,
				Tool: strings.TrimSpace(v.control.Capabilities[capName]),
			}
			byCap[capName] = c
		}
		return c
	}
	var out []task.Question
	matchedPlugins := map[string]bool{}
	idxByPlugin := map[string]int{}
	for _, pq := range res.ReviewQuestions {
		idxByPlugin[pq.Plugin]++
		idx := idxByPlugin[pq.Plugin]
		if !matchesAnyGlob(pq.Question.Inputs, normPaths) {
			continue
		}
		name := fmt.Sprintf("plugin/%s/%d", pq.Plugin, idx)
		out = append(out, task.RuleQuestion(name, pq.Question.Question, pq.Question.Question))
		matchedPlugins[pq.Plugin] = true
		for _, capName := range pq.Question.Capabilities {
			c := ensureCap(capName)
			if !slices.Contains(c.Plugins, pq.Plugin) {
				c.Plugins = append(c.Plugins, pq.Plugin)
			}
			if !slices.Contains(c.Questions, name) {
				c.Questions = append(c.Questions, name)
			}
		}
	}
	for _, pName := range slices.Sorted(maps.Keys(matchedPlugins)) {
		for _, capName := range pluginRequires[pName] {
			c := ensureCap(capName)
			if !slices.Contains(c.Plugins, pName) {
				c.Plugins = append(c.Plugins, pName)
			}
		}
	}

	var caps []reviewCapability
	if len(byCap) > 0 {
		caps = make([]reviewCapability, 0, len(byCap))
		for _, capName := range slices.Sorted(maps.Keys(byCap)) {
			c := *byCap[capName]
			slices.Sort(c.Plugins)
			caps = append(caps, c)
		}
	}
	return out, caps, reviewSkills
}

// pluginReviewQuestions collects path-matched review questions from configured
// plugins without mutating any core types or lifecycle states.
func (r *Repo) pluginReviewQuestions(ctx context.Context, v *view, changedPaths []string) []task.Question {
	qs, _, _ := r.pluginReviewContext(ctx, v, changedPaths)
	return qs
}

// filterAndMergeBuildingSkills enforces manifest-declared [[skills]] stage
// scoping for builder guidance: any enrich-returned skill that matches a
// declared skill (by name or normalized path) whose When list does not include
// StageBuilding is dropped; undeclared dynamic skills pass through; and any
// StageBuilding declared skills not already present are appended.
func filterAndMergeBuildingSkills(skills []plugin.PluginSkillRef, matched []plugin.Plugin) []plugin.PluginSkillRef {
	if len(matched) == 0 {
		return skills
	}
	type skillKey struct{ plugin, key string }
	declaredByName := map[skillKey]bool{}
	declaredByPath := map[skillKey]bool{}
	for _, p := range matched {
		for _, decl := range p.Manifest.Skills {
			allowBuild := slices.Contains(decl.When, plugin.StageBuilding)
			declaredByName[skillKey{p.Manifest.Name, decl.Name}] = allowBuild
			if decl.Path != "" {
				declaredByPath[skillKey{p.Manifest.Name, path.Clean(decl.Path)}] = allowBuild
			}
		}
	}

	seenName := map[skillKey]bool{}
	seenPath := map[skillKey]bool{}
	out := make([]plugin.PluginSkillRef, 0, len(skills))
	for _, sk := range skills {
		if allow, declared := declaredByName[skillKey{sk.Plugin, sk.Skill.Name}]; declared && !allow {
			continue
		}
		cleanPath := ""
		if sk.Skill.Path != "" {
			cleanPath = path.Clean(sk.Skill.Path)
			if allow, declared := declaredByPath[skillKey{sk.Plugin, cleanPath}]; declared && !allow {
				continue
			}
		}
		if seenName[skillKey{sk.Plugin, sk.Skill.Name}] || (cleanPath != "" && seenPath[skillKey{sk.Plugin, cleanPath}]) {
			continue
		}
		seenName[skillKey{sk.Plugin, sk.Skill.Name}] = true
		if cleanPath != "" {
			seenPath[skillKey{sk.Plugin, cleanPath}] = true
		}
		out = append(out, sk)
	}

	for _, p := range matched {
		for _, decl := range p.Manifest.SkillsForStage(plugin.StageBuilding) {
			cleanPath := path.Clean(decl.Path)
			if seenName[skillKey{p.Manifest.Name, decl.Name}] || seenPath[skillKey{p.Manifest.Name, cleanPath}] {
				continue
			}
			seenName[skillKey{p.Manifest.Name, decl.Name}] = true
			seenPath[skillKey{p.Manifest.Name, cleanPath}] = true
			out = append(out, plugin.PluginSkillRef{
				Plugin: p.Manifest.Name,
				Skill: plugin.SkillRef{
					Name:        decl.Name,
					Path:        decl.Path,
					Description: decl.Description,
				},
			})
		}
	}
	return out
}

// pluginBuilderGuidance gathers path-matched advisory SpecSections and Skills
// from configured plugins for inclusion in a builder's launch prompt.
func (j *job) pluginBuilderGuidance(ctx context.Context, t task.Task, base, head string) string {
	if j.view == nil || len(j.view.control.Plugins.Dirs) == 0 {
		return ""
	}
	var candidates []string
	// Only pass literal (non-wildcard) paths from touches directly; glob
	// entries expand against tracked repository entries below.
	for _, g := range t.Touches {
		if !glob.HasWildcard(g) {
			candidates = append(candidates, g)
		}
	}
	if base != "" && head != "" && base != head {
		if out, err := j.git().Run(ctx, nil, "diff-tree", "-r", "--name-only", "-z", base, head); err == nil {
			for _, p := range strings.Split(string(out), "\x00") {
				if p != "" && !trunk.TaskFile(p) {
					candidates = append(candidates, p)
				}
			}
		}
	}
	if j.trunk != nil && j.view.Commit != "" && len(t.Touches) > 0 {
		if entries, err := j.trunk.Entries(ctx, j.view.Commit); err == nil {
			var matched []string
			for _, e := range entries {
				if trunk.TaskFile(e.Path) {
					continue
				}
				if slices.ContainsFunc(t.Touches, func(g string) bool { return task.Matches(g, e.Path) }) {
					matched = append(matched, e.Path)
				}
			}
			candidates = append(candidates, capRepresentativePaths(matched, maxBuilderGuidancePaths)...)
		}
	}
	res, pluginDirs, pluginRequires, matched := j.enrichForPaths(ctx, j.view, candidates)
	res.Skills = filterAndMergeBuildingSkills(res.Skills, matched)
	return formatPluginGuidance(res, pluginDirs, boundMatchedCapabilities(matched, pluginRequires, j.view.control.Capabilities))
}

func boundMatchedCapabilities(matched []plugin.Plugin, pluginRequires map[string][]string, caps map[string]string) map[string]string {
	if len(matched) == 0 || len(caps) == 0 {
		return nil
	}
	var out map[string]string
	for _, p := range matched {
		reqs := p.Manifest.Requires
		if len(reqs) == 0 {
			reqs = pluginRequires[p.Manifest.Name]
		}
		for _, capName := range reqs {
			if tool := strings.TrimSpace(caps[capName]); tool != "" {
				if out == nil {
					out = map[string]string{}
				}
				out[capName] = tool
			}
		}
	}
	return out
}

// capRepresentativePaths bounds a large matched path set (e.g. from a "**"
// sweep task) to at most limit paths while prioritizing coverage across
// distinct file extensions and directories.
func capRepresentativePaths(paths []string, limit int) []string {
	if len(paths) <= limit || limit <= 0 {
		return paths
	}
	var (
		out      []string
		overflow []string
		seenKey  = map[string]bool{}
	)
	for _, p := range paths {
		ext := strings.ToLower(path.Ext(p))
		dir := path.Dir(p)
		repKey := dir + "\x00" + ext
		if ext == "" {
			repKey = path.Base(p)
		}
		if !seenKey[repKey] {
			seenKey[repKey] = true
			out = append(out, p)
			if len(out) == limit {
				return out
			}
		} else {
			overflow = append(overflow, p)
		}
	}
	for _, p := range overflow {
		if len(out) >= limit {
			break
		}
		out = append(out, p)
	}
	return out
}

func readBoundedRegularFile(filePath string, maxBytes int64) (string, bool) {
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return "", false
	}
	f, err := os.Open(filePath)
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return "", false
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", false
	}
	return text, true
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for i := 0; i < len(s); {
		_, w := utf8.DecodeRuneInString(s[i:])
		if i+w > maxBytes {
			break
		}
		i += w
		n = i
	}
	return s[:n] + "\n..."
}

func formatPluginGuidance(res plugin.EnrichResult, pluginDirs map[string]string, boundCaps map[string]string) string {
	if len(res.SpecSections) == 0 && len(res.Skills) == 0 && len(boundCaps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Advisory plugin guidance\n\n")
	b.WriteString("The following guidance and skills come from repository plugins matching this task's files.\n")
	for _, s := range res.SpecSections {
		fmt.Fprintf(&b, "\n### %s (plugin: %s)\n\n%s\n", strings.TrimSpace(s.Section.Heading), s.Plugin, strings.TrimSpace(s.Section.Body))
	}
	if len(boundCaps) > 0 {
		b.WriteString("\n### Verification evidence receipts\n")
		for _, capName := range slices.Sorted(maps.Keys(boundCaps)) {
			tool := boundCaps[capName]
			fmt.Fprintf(&b,
				"\n- Capability `%s` (bound to `%s`): after committing your final changes, record a machine-verified evidence receipt on the clean commit with:\n  `spindle gate evidence --capability %s --url <url> --console-errors 0 --network-errors 0 --screenshot <path>`\n  (or explain in report.toml's `not_done` why live verification could not run in this environment).\n",
				capName, tool, capName,
			)
		}
	}
	if len(res.Skills) > 0 {
		b.WriteString("\n### Recommended skills\n")
		for _, sk := range res.Skills {
			skillPath := sk.Skill.Path
			if dir := pluginDirs[sk.Plugin]; dir != "" {
				skillPath = filepath.Join(dir, filepath.FromSlash(sk.Skill.Path))
			}
			line := fmt.Sprintf("\n- `%s` (plugin: `%s`, path: `%s`)", sk.Skill.Name, sk.Plugin, skillPath)
			if desc := strings.TrimSpace(sk.Skill.Description); desc != "" {
				line += ": " + desc
			}
			b.WriteString(line + "\n")
			if skillPath != "" {
				if text, ok := readBoundedRegularFile(skillPath, maxPluginSkillEmbedBytes); ok && b.Len()+len(text)+2 <= maxPluginGuidanceBytes {
					b.WriteString("\n" + text + "\n")
				}
			}
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > maxPluginGuidanceBytes {
		out = truncateUTF8Bytes(out, maxPluginGuidanceBytes)
	}
	return out
}

// affectedByPlugins discovers configured plugins and runs matching affected
// adapters for changed paths.
func (r *Repo) affectedByPlugins(ctx context.Context, workDir string, cfg PluginsConfig, changed []string) (plugin.AffectedResult, []string) {
	if len(cfg.Dirs) == 0 || len(changed) == 0 {
		return plugin.AffectedResult{}, nil
	}
	plugins, warns := r.discoverPlugins(workDir, r.main, cfg)
	if len(plugins) == 0 {
		return plugin.AffectedResult{}, warns
	}
	res := pluginRunner(cfg).Affected(ctx, plugins, plugin.AffectedRequest{
		RepoRoot:     workDir,
		ChangedPaths: changed,
	})
	return res, warns
}

// checkPluginAdmit invokes matching plugins' optional `admit` hooks for every
// non-stub draft in ids. Core stays domain-agnostic: plugins inspect the draft
// metadata and spec markdown and return declarative problems/warnings.
func (r *Repo) checkPluginAdmit(ctx context.Context, tr *trunk.Trunk, after *view, ids []string) ([]string, error) {
	if after == nil || len(after.control.Plugins.Dirs) == 0 {
		return nil, nil
	}
	plugins, warns := r.discoverPlugins(r.main, "", after.control.Plugins)
	for _, w := range warns {
		r.Log(w)
	}
	var admitPlugins []plugin.Plugin
	for _, p := range plugins {
		if _, ok := p.CommandPath(plugin.CommandAdmit); ok {
			admitPlugins = append(admitPlugins, p)
		}
	}
	if len(admitPlugins) == 0 {
		return nil, nil
	}
	foldersByID := make(map[string]task.Folder, len(after.Folders))
	for _, f := range after.Folders {
		foldersByID[f.ID()] = f
	}
	var trunkEntries []trunk.Entry
	if tr != nil && after.Commit != "" {
		if entries, err := tr.Entries(ctx, after.Commit); err == nil {
			trunkEntries = entries
		}
	}
	runner := pluginRunner(after.control.Plugins)
	var (
		problems []string
		warnings []string
	)
	for _, id := range ids {
		tk, ok := after.graph.Task(id)
		if !ok || tk.Stub {
			continue
		}
		folder, ok := foldersByID[id]
		if !ok || !folder.HasSpec {
			continue
		}
		matchPaths := slices.Clone(tk.Touches)
		if len(trunkEntries) > 0 && len(tk.Touches) > 0 {
			matchedPlugin := make([]bool, len(admitPlugins))
			remaining := 0
			for i, p := range admitPlugins {
				if p.MatchesAny(matchPaths) {
					matchedPlugin[i] = true
				} else {
					remaining++
				}
			}
			for _, e := range trunkEntries {
				if remaining == 0 {
					break
				}
				if trunk.TaskFile(e.Path) {
					continue
				}
				if !slices.ContainsFunc(tk.Touches, func(g string) bool { return task.Matches(g, e.Path) }) {
					continue
				}
				added := false
				for i, p := range admitPlugins {
					if matchedPlugin[i] {
						continue
					}
					if p.MatchesPath(e.Path) {
						matchedPlugin[i] = true
						remaining--
						if !added {
							matchPaths = append(matchPaths, e.Path)
							added = true
						}
					}
				}
			}
		}
		accepts := make([]plugin.AdmitAccept, 0, len(tk.Accept))
		for _, a := range tk.Accept {
			accepts = append(accepts, plugin.AdmitAccept{
				Rule:        a.Rule,
				Check:       a.Check,
				Gate:        a.Gate,
				Question:    a.Question,
				Deliverable: a.Deliverable,
			})
		}
		res, err := runner.Admit(ctx, admitPlugins, matchPaths, plugin.AdmitRequest{
			RepoRoot:     r.main,
			TaskID:       tk.ID,
			Title:        tk.Title,
			Touches:      slices.Clone(tk.Touches),
			SpecMarkdown: string(folder.Spec),
			Accept:       accepts,
			Capabilities: after.control.Capabilities,
		})
		if err != nil {
			r.Log(fmt.Sprintf("plugin admit failed for %s: %v", tk.ID, err))
			continue
		}
		for _, f := range res.Faults {
			r.Log(f.String())
		}
		for _, w := range res.Warnings {
			warnings = append(warnings, fmt.Sprintf("task %s: plugin %s: %s", tk.ID, w.Plugin, w.Message))
		}
		for _, p := range res.Problems {
			problems = append(problems, fmt.Sprintf("task %s: plugin %s: %s", tk.ID, p.Plugin, p.Message))
		}
	}
	if len(problems) > 0 {
		return warnings, &DraftError{Err: fmt.Errorf("%s", strings.Join(problems, "\n"))}
	}
	return warnings, nil
}

func joinAffectedCommands(cmds []string) string {
	if len(cmds) == 1 {
		return cmds[0]
	}
	parts := make([]string, len(cmds))
	for i, c := range cmds {
		parts[i] = "(" + c + ")"
	}
	return strings.Join(parts, " && ")
}

// expandChangedWithTargets merges changed paths with plugin-returned Targets.
// Directory targets (including "." and "./sub/dir") are expanded to the files
// within those directories under workDir so gate input globs match them.
func expandChangedWithTargets(workDir string, changed, targets []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(strings.ReplaceAll(p, `\`, "/"))
		p = strings.TrimPrefix(p, "./")
		p = path.Clean(p)
		if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") || trunk.TaskFile(p) {
			return
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, c := range changed {
		add(c)
	}
	for _, raw := range targets {
		t := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
		t = strings.TrimPrefix(t, "./")
		t = path.Clean(t)
		if t == "" || t == ".." || strings.HasPrefix(t, "../") || strings.HasPrefix(t, "/") {
			continue
		}
		if workDir != "" {
			targetFS := workDir
			if t != "." {
				targetFS = filepath.Join(workDir, filepath.FromSlash(t))
			}
			if isDir(targetFS) {
				_ = filepath.WalkDir(targetFS, func(p string, d fs.DirEntry, err error) error {
					if err != nil {
						return nil
					}
					if d.IsDir() {
						name := d.Name()
						if name == ".git" || name == ".spindle" {
							return filepath.SkipDir
						}
						return nil
					}
					if rel, rerr := filepath.Rel(workDir, p); rerr == nil {
						add(filepath.ToSlash(rel))
					}
					return nil
				})
			}
		}
		if t != "." {
			add(t)
		}
	}
	slices.Sort(out)
	return out
}

// gateTemplateToFolder converts a plugin GateTemplate into a gate.Folder for
// parsing, proving, and trunk commits.
func gateTemplateToFolder(tpl plugin.GateTemplate) gate.Folder {
	files := []trunk.File{
		{
			Path: gate.Dir + "/" + tpl.Name + "/gate.toml",
			Data: []byte(tpl.GateTOML),
		},
	}
	for _, pl := range tpl.Plants {
		if pl.Patch != "" {
			files = append(files, trunk.File{
				Path: gate.Dir + "/" + tpl.Name + "/plants/" + pl.Name + ".patch",
				Data: []byte(pl.Patch),
			})
		}
		for _, f := range pl.Files {
			files = append(files, trunk.File{
				Path: gate.Dir + "/" + tpl.Name + "/plants/" + pl.Name + "/" + f.Path,
				Data: []byte(f.Data),
				Exec: f.Exec,
			})
		}
	}
	return gate.Folder{Name: tpl.Name, Files: files}
}

// templateProver adapts gate.Prover to plugin.TemplateProver, verifying that
// every plugin gate template parses cleanly, remains non-blocking
// (blocks = "proposed"), passes on unmodified trunk, and fails on every plant.
func (r *Repo) templateProver(t *trunk.Trunk, setup, commit string) plugin.TemplateProver {
	prover := gate.Prover{
		Trunk:  t,
		Runner: r.gateRunner(),
		Setup:  setup,
		Logs:   filepath.Join(r.dir, "plugin-template-proofs"),
	}
	return plugin.TemplateProverFunc(func(ctx context.Context, tpl plugin.GateTemplate) (plugin.ProofResult, error) {
		folder := gateTemplateToFolder(tpl)
		parsedGate, problems := gate.Parse(folder)
		if len(problems) > 0 {
			faults := make([]string, len(problems))
			for i, p := range problems {
				faults[i] = p.Error()
			}
			return plugin.ProofResult{Proven: false, Faults: faults}, nil
		}
		if parsedGate.Blocks != gate.Proposed {
			return plugin.ProofResult{
				Proven: false,
				Faults: []string{fmt.Sprintf("gate template %q must have blocks = %q (got %q)", tpl.Name, gate.Proposed, parsedGate.Blocks)},
			}, nil
		}
		proof, err := prover.Prove(ctx, parsedGate, commit)
		if err != nil {
			return plugin.ProofResult{}, err
		}
		return plugin.ProofResult{
			Proven:  proof.Proven(),
			Faults:  proof.Faults,
			Unknown: proof.Unknown,
		}, nil
	})
}

type fastTierObservation struct {
	Commit   string        `json:"commit"`
	Duration time.Duration `json:"duration"`
	At       time.Time     `json:"at"`
}

// recordFastTierObservation persists a measured full landing-gate runtime for
// asynchronous fast-tier proposal reconciliation on the next upkeep pass.
func (r *Repo) recordFastTierObservation(commit string, dur time.Duration) {
	if commit == "" || dur <= 0 {
		return
	}
	r.mutateUpkeepState(func(st *upkeepState) bool {
		if st.FastTier == nil || dur > st.FastTier.Duration || st.FastTier.Commit != commit {
			st.FastTier = &fastTierObservation{
				Commit:   commit,
				Duration: dur,
				At:       r.Now(),
			}
			return true
		}
		return false
	})
}

// reconcileFastTierProposals invokes matching plugins' propose_fast_tiers hook
// when measured full landing-gate duration exceeds control.Plugins.FastTierThreshold
// and neither [gates].edited nor [gates].affected is configured. Valid
// proposals (with any bundled gate templates verified via gate.Prover, refusing
// unproven templates) are committed cleanly and deduplicated on trunk.
func (s *server) reconcileFastTierProposals(ctx context.Context, v *view, obs fastTierObservation) (bool, error) {
	if v == nil || len(v.control.Plugins.Dirs) == 0 {
		return false, nil
	}
	if strings.TrimSpace(v.control.Gates.Edited) != "" || strings.TrimSpace(v.control.Gates.Affected) != "" {
		return false, nil
	}
	threshold := v.control.Plugins.FastTierThreshold
	if threshold <= 0 {
		threshold = plugin.DefaultFastTierThreshold
	}
	if obs.Duration <= threshold {
		return false, nil
	}

	plugins, warns := s.discoverPlugins(s.main, "", v.control.Plugins)
	for _, w := range warns {
		s.Log(w)
	}
	if len(plugins) == 0 {
		return false, nil
	}

	entries, err := s.trunk.Entries(ctx, v.Commit)
	if err != nil {
		return false, err
	}
	repoFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !trunk.TaskFile(e.Path) {
			repoFiles = append(repoFiles, e.Path)
		}
	}
	if len(repoFiles) == 0 {
		return false, nil
	}

	var configuredGates []string
	for _, g := range v.gates {
		if g.Blocks != gate.No {
			configuredGates = append(configuredGates, g.Name)
		}
	}
	if strings.TrimSpace(v.control.Gates.Full) != "" {
		configuredGates = append(configuredGates, "full")
	}

	res, err := pluginRunner(v.control.Plugins).ProposeFastTiers(ctx, plugins, repoFiles, plugin.FastTierRequest{
		RepoRoot:            s.main,
		FullDurationSeconds: obs.Duration.Seconds(),
		ThresholdSeconds:    threshold.Seconds(),
		HasEditedTier:       false,
		HasAffectedTier:     false,
		ConfiguredGates:     configuredGates,
	})
	if err != nil {
		return false, err
	}
	for _, w := range res.Warnings {
		s.Log(w.String())
	}

	anyChanged := false
	for _, prop := range res.Proposals {
		if v.open(prop.Task.ID) || v.closed[prop.Task.ID] != "" {
			continue // already open or closed on trunk
		}
		committed, cerr := s.commitProposedTask(ctx, v, prop)
		if cerr != nil {
			return anyChanged, cerr
		}
		if committed {
			anyChanged = true
		}
	}
	return anyChanged, nil
}

// verifyTemplatesForCommit proves candidate gate templates against commit via
// gate.Prover, returning only templates that pass proof with blocks="proposed".
func (s *server) verifyTemplatesForCommit(ctx context.Context, pluginName, setup, commit string, templates []plugin.GateTemplate) []plugin.GateTemplate {
	if len(templates) == 0 {
		return nil
	}
	prover := s.templateProver(s.trunk, setup, commit)
	verified, rejected := plugin.FilterVerifiedTemplates(ctx, templates, prover)
	for _, rej := range rejected {
		s.Log(fmt.Sprintf("plugin %s: refused unproven gate template %q: %s", pluginName, rej.Template.Name, rej.Reason))
	}
	var out []plugin.GateTemplate
	for _, tpl := range verified {
		parsedGate, probs := gate.Parse(gateTemplateToFolder(tpl))
		if len(probs) > 0 || parsedGate.Blocks != gate.Proposed {
			s.Log(fmt.Sprintf("plugin %s: refused gate template %q (must be valid with blocks = %q)", pluginName, tpl.Name, gate.Proposed))
			continue
		}
		out = append(out, tpl)
	}
	return out
}

// commitProposedTask validates a plugin's ProposedTask against trunk (profile,
// needs, graph cycles, accept.gate references), proves any bundled
// GateTemplates via gate.Prover (refusing unproven templates and strictly
// preserving blocks = "proposed"), and commits the proposal atomically on trunk
// if no open or closed task with the same ID exists.
func (s *server) commitProposedTask(ctx context.Context, v *view, prop plugin.PluginTaskProposal) (bool, error) {
	pt := prop.Task
	if problems := plugin.ValidateProposedTask(pt); len(problems) > 0 {
		s.Log(fmt.Sprintf("plugin %s: refused invalid proposed task %q: %s", prop.Plugin, pt.ID, problems[0].Error()))
		return false, nil
	}
	taskTOML := pt.RenderTaskTOML()
	dir := tasksDir + pt.ID
	draft := trunk.Draft{
		ID: pt.ID,
		Files: []trunk.File{
			{Path: dir + "/task.toml", Data: []byte(taskTOML)},
			{Path: dir + "/spec.md", Data: []byte(pt.Spec)},
		},
	}
	if _, probs := task.Parse(draft.Folder()); len(probs) > 0 {
		s.Log(fmt.Sprintf("plugin %s: proposed task %q failed task validation: %s", prop.Plugin, pt.ID, probs[0].Error()))
		return false, nil
	}

	// Pre-filter bundled gate templates against all existing gate folders on
	// trunk (including malformed ones) before spawning proof worktrees.
	existingOnView := map[string]bool{}
	for _, f := range v.gateFolders {
		existingOnView[f.Name] = true
	}
	for _, g := range v.gates {
		existingOnView[g.Name] = true
	}
	var templatesToProve []plugin.GateTemplate
	for _, tpl := range pt.GateTemplates {
		if existingOnView[tpl.Name] {
			continue
		}
		templatesToProve = append(templatesToProve, tpl)
	}

	// Verify candidate gate templates via gate.Prover before touching trunk.
	// Unproven templates are refused and never added.
	verifiedTemplates := s.verifyTemplatesForCommit(ctx, prop.Plugin, v.control.Setup, v.Commit, templatesToProve)

	commitCtx, cancel := s.within(ctx, s.Limits.ServerRun)
	defer cancel()

	created := false
	baseCommit := ""
	var gatesUsed []gate.Gate
	commit, err := s.trunk.Commit(commitCtx, func(st trunk.State) (trunk.Change, error) {
		created = false
		// Deduplicate against latest trunk: at most one open or closed task per ID.
		for _, f := range st.Folders {
			if f.ID() == pt.ID {
				return trunk.Change{}, nil
			}
		}
		if closedOutcome(st, pt.ID) != "" {
			return trunk.Change{}, nil
		}
		for _, cf := range st.Closed {
			if cf.ID == pt.ID {
				return trunk.Change{}, nil
			}
		}

		// Re-check .spindle.toml on latest trunk: ensure fast tiers were not
		// added concurrently and validate pt.Profile against trunk's profiles.
		ctrl := v.control
		if parsed, perr := parseControl(st.Control); perr == nil {
			ctrl = parsed
			if strings.TrimSpace(parsed.Gates.Edited) != "" || strings.TrimSpace(parsed.Gates.Affected) != "" {
				return trunk.Change{}, nil
			}
		}
		if pt.Profile != "" && ctrl.Profiles != nil {
			if _, ok := ctrl.Profiles[pt.Profile]; !ok {
				s.Log(fmt.Sprintf("plugin %s: refused proposed task %q: profile %q is not in %s", prop.Plugin, pt.ID, pt.Profile, controlFile))
				return trunk.Change{}, nil
			}
		}

		// Validate pt.Needs and graph integrity against latest trunk folders/closings.
		graph := task.NewGraph(append(slices.Clone(st.Folders), draft.Folder()), st.Closed)
		if probs := graph.Problems(pt.ID); len(probs) > 0 {
			s.Log(fmt.Sprintf("plugin %s: refused proposed task %q: %s", prop.Plugin, pt.ID, probs[0].Error()))
			return trunk.Change{}, nil
		}

		gates := v.gates
		folders := v.gateFolders
		if st.Commit != v.Commit {
			if cached, gerr := s.loadTrunkGates(commitCtx, s.trunk, st.Commit); gerr == nil {
				gates = cached.gates
				folders = cached.folders
			}
		}
		gatesUsed = gates
		existingGateFolders := map[string]bool{}
		validTrunkGates := map[string]bool{}
		for _, f := range folders {
			existingGateFolders[f.Name] = true
		}
		for _, g := range gates {
			existingGateFolders[g.Name] = true
			validTrunkGates[g.Name] = true
		}

		// Filter verified templates against latest trunk gate folders; if trunk
		// moved with non-task changes since initial proving, re-verify against st.Commit.
		var candidateTemplates []plugin.GateTemplate
		for _, tpl := range verifiedTemplates {
			if !existingGateFolders[tpl.Name] {
				candidateTemplates = append(candidateTemplates, tpl)
			}
		}
		if len(candidateTemplates) > 0 && st.Commit != v.Commit && !s.onlyTaskFilesChanged(v.Commit, st.Commit) {
			candidateTemplates = s.verifyTemplatesForCommit(commitCtx, prop.Plugin, ctrl.Setup, st.Commit, candidateTemplates)
		}

		addedGates := map[string]bool{}
		for _, tpl := range candidateTemplates {
			addedGates[tpl.Name] = true
		}
		// Ensure every accept.gate reference resolves to an existing trunk gate
		// or a newly verified template being added in this commit.
		for _, a := range pt.Accept {
			if a.Gate != "" && !validTrunkGates[a.Gate] && !addedGates[a.Gate] {
				s.Log(fmt.Sprintf("plugin %s: refused proposed task %q: accept references missing/unproven gate %q", prop.Plugin, pt.ID, a.Gate))
				return trunk.Change{}, nil
			}
		}

		ch := trunk.Change{
			Message: fmt.Sprintf("chore(spindle): propose %s from plugin %s", pt.ID, prop.Plugin),
			Put:     slices.Clone(draft.Files),
		}
		for _, tpl := range candidateTemplates {
			folder := gateTemplateToFolder(tpl)
			ch.Put = append(ch.Put, folder.Files...)
		}
		baseCommit = st.Commit
		created = true
		return ch, nil
	})
	if err == nil && created && commit != "" {
		s.carryForwardGateProofs(baseCommit, commit, gatesUsed)
	}
	return created, err
}
