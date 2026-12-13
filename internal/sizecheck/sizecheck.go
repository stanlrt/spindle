// Package sizecheck applies the task size rules of spec §4.1: quick mode sends
// a one-task plan to plan mode, leaf checks gate plan-mode leaves, and promote
// rules decide when a running task is re-split.
package sizecheck

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/pathclass"
	"github.com/stanlrt/spindle/internal/plan"
)

// schemaClass is the path class whose files send a task to plan mode.
const schemaClass = "schema"

// Verdict is the outcome of one size rule set. Reasons is empty when OK.
type Verdict struct {
	OK      bool
	Reasons []string
}

// Facts are the observed changes a promote check judges.
type Facts struct {
	ChangedFiles []string
	// Declared lists the files the task declares.
	Declared []string
	// OtherDeclared lists the files declared by the task's siblings and
	// other tasks in the run.
	OtherDeclared []string
	DiffLines     int
}

// Quick applies the quick-mode rules (reading 4): a one-task plan goes to plan
// mode when any rule fails.
func Quick(root string, t *plan.Task, cfg *config.Config) Verdict {
	return verdict(sizeReasons(root, t, cfg, true))
}

// Leaf applies the leaf rules in plan mode. It is the quick rules without
// the produces and schema checks.
func Leaf(root string, t *plan.Task, cfg *config.Config) Verdict {
	return verdict(sizeReasons(root, t, cfg, false))
}

// Promote reports whether a running task must be re-split: a changed file
// outside its declared set, or a diff over max_diff_lines.
func Promote(f Facts, th config.Thresholds) Verdict {
	var reasons []string
	declared := cleanSet(f.Declared, f.OtherDeclared)
	var undeclared []string
	for _, file := range f.ChangedFiles {
		if !declared[path.Clean(file)] {
			undeclared = append(undeclared, path.Clean(file))
		}
	}
	if len(undeclared) > 0 {
		slices.Sort(undeclared)
		reasons = append(reasons, "undeclared files: "+strings.Join(slices.Compact(undeclared), ", "))
	}
	if f.DiffLines > th.MaxDiffLines {
		reasons = append(reasons, fmt.Sprintf("diff %d lines > %d", f.DiffLines, th.MaxDiffLines))
	}
	return verdict(reasons)
}

// sizeReasons collects every failed rule in a fixed order. quick adds the
// produces and schema rules.
func sizeReasons(root string, t *plan.Task, cfg *config.Config, quick bool) []string {
	th := cfg.Thresholds
	var reasons []string
	if n := len(cleanSet(t.Files)); n > th.MaxFiles {
		reasons = append(reasons, fmt.Sprintf("files %d > %d", n, th.MaxFiles))
	}
	roots := pathclass.ModuleRoots(root, cfg.Modules.Markers, t.Files)
	if n := len(roots); n > th.MaxModules {
		reasons = append(reasons, fmt.Sprintf("module roots %d > %d (%s)", n, th.MaxModules, strings.Join(roots, ", ")))
	}
	if quick {
		if len(t.Produces) > 0 {
			reasons = append(reasons, "produces declared")
		}
		if schema := pathclass.Classify(cfg.Classes, t.Files)[schemaClass]; len(schema) > 0 {
			reasons = append(reasons, "schema files: "+strings.Join(schema, ", "))
		}
	}
	if len(t.OpenQuestions) > 0 {
		reasons = append(reasons, "open question")
	}
	if strings.TrimSpace(t.Test) == "" {
		reasons = append(reasons, "no test command")
	}
	if t.SectionLines > th.MaxBriefLines {
		reasons = append(reasons, fmt.Sprintf("brief %d lines > %d", t.SectionLines, th.MaxBriefLines))
	}
	return reasons
}

// cleanSet returns the cleaned paths of every list as a set.
func cleanSet(lists ...[]string) map[string]bool {
	set := make(map[string]bool)
	for _, list := range lists {
		for _, p := range list {
			set[path.Clean(p)] = true
		}
	}
	return set
}

func verdict(reasons []string) Verdict {
	return Verdict{OK: len(reasons) == 0, Reasons: reasons}
}
