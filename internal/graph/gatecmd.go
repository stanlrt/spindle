package graph

import (
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
)

// CodeCheckCmd returns a leaf's code-check command: its test, then each
// scoped gate of the classes of its files over the files' directories (F52).
// With no scoped gate it is exactly t.Test.
func CodeCheckCmd(cfg *config.Config, t *plan.Task) string {
	return scopedCheck(cfg, t.Test, t.Files)
}

// ParentCheckCmd returns a parent's check command: its integration test, then
// each scoped gate of the classes of leafFiles (the files of every leaf under
// p) over their directories (F52). With no scoped gate it is exactly
// p.IntegrationTest.
func ParentCheckCmd(cfg *config.Config, p *plan.Task, leafFiles []string) string {
	return scopedCheck(cfg, p.IntegrationTest, leafFiles)
}

// scopedCheck appends " && " plus the expanded Scoped template of each gate
// of the always class and of the classes of files, in walker.gates order
// (always first, then classes sorted, once per gate name). With no files
// there is no directory to scope a gate to, so the result is test alone.
func scopedCheck(cfg *config.Config, test string, files []string) string {
	if len(files) == 0 {
		return test
	}
	classes := []string{"always"}
	var matched []string
	for c := range pathclass.Classify(cfg.Classes, files) {
		matched = append(matched, c)
	}
	sort.Strings(matched)
	classes = append(classes, matched...)
	dirs := gateDirs(files)
	parts := []string{test}
	seen := map[string]bool{}
	for _, c := range classes {
		for _, g := range cfg.Gates[c] {
			if seen[g.Name] {
				continue
			}
			seen[g.Name] = true
			if g.Scoped != "" {
				parts = append(parts, strings.ReplaceAll(g.Scoped, "{dirs}", dirs))
			}
		}
	}
	return strings.Join(parts, " && ")
}

// gateDirs is the {dirs} expansion: the sorted unique directory of each file,
// "./"-prefixed (a root file gives "./."), each shell-quoted the way
// shellLine quotes a shell word, joined by spaces.
func gateDirs(files []string) string {
	dirs := make([]string, 0, len(files))
	for _, f := range files {
		dirs = append(dirs, "./"+path.Dir(f))
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	for i, d := range dirs {
		if strings.IndexFunc(d, func(r rune) bool { return !isPlainShellRune(r) }) >= 0 {
			dirs[i] = shellQuote(d)
		}
	}
	return strings.Join(dirs, " ")
}
