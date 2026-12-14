package graph

import (
	"maps"
	"path"
	"slices"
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

// BranchGates lists the gates that apply to a branch whose diff has the
// classes of branchClasses (pathclass.Classify of the branch diff, as
// Input.BranchClasses): the always class and then each class, once per gate
// name, in the gate order of the gate steps (record.go's Run section).
func BranchGates(cfg *config.Config, branchClasses map[string][]string) []config.Gate {
	return classGates(cfg, slices.Collect(maps.Keys(branchClasses)))
}

// classGates lists the gates of the always class and then of each class of
// names, the names in sorted order, once per gate name.
func classGates(cfg *config.Config, names []string) []config.Gate {
	classes := append([]string{"always"}, slices.Sorted(slices.Values(names))...)
	var out []config.Gate
	seen := map[string]bool{}
	for _, c := range classes {
		for _, g := range cfg.Gates[c] {
			if !seen[g.Name] {
				seen[g.Name] = true
				out = append(out, g)
			}
		}
	}
	return out
}

// scopedCheck appends " && " plus the expanded Scoped template of each gate
// of the always class and of the classes of files, in classGates order. Every
// scoped gate gets the directories of all of files, whatever class the gate
// is in: a per-class template must accept the directories of other classes.
// With no files there is no directory to scope a gate to, so the result is
// test alone.
func scopedCheck(cfg *config.Config, test string, files []string) string {
	if len(files) == 0 {
		return test
	}
	dirs := gateDirs(files)
	parts := []string{test}
	for _, g := range classGates(cfg, slices.Collect(maps.Keys(pathclass.Classify(cfg.Classes, files)))) {
		if g.Scoped != "" {
			parts = append(parts, strings.ReplaceAll(g.Scoped, "{dirs}", dirs))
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
		dirs[i] = shellWord(d)
	}
	return strings.Join(dirs, " ")
}
