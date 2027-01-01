package doctor

import (
	"fmt"
	"io"
	"strings"

	"github.com/stanlrt/spindle/skills"
)

// SkillsChecks inspects ~/.agents/skills/ for the bundled Spindle skills and
// reports ok when all are installed and current, or info with a repair command
// when any are missing, outdated, retired, or shadowed by an unmanaged skill.
func SkillsChecks(home string) Check {
	return func(string) []Finding {
		st := skills.Check(home)
		if st.Dir == "" {
			return nil
		}
		if st.Detail != "" {
			return []Finding{{Warn: true, Text: "spindle skills: " + st.Detail}}
		}
		if st.OK {
			return []Finding{{Text: fmt.Sprintf("spindle skills installed (%d in %s)", len(st.Installed), st.Dir)}}
		}
		var parts []string
		if len(st.Missing) > 0 {
			parts = append(parts, fmt.Sprintf("missing %s", strings.Join(st.Missing, ", ")))
		}
		if len(st.Outdated) > 0 {
			parts = append(parts, fmt.Sprintf("outdated %s", strings.Join(st.Outdated, ", ")))
		}
		if len(st.Retired) > 0 {
			parts = append(parts, fmt.Sprintf("retired %s", strings.Join(st.Retired, ", ")))
		}
		if len(st.Foreign) > 0 {
			parts = append(parts, fmt.Sprintf("unmanaged %s", strings.Join(st.Foreign, ", ")))
		}
		suffix := ""
		if len(st.Missing) > 0 || len(st.Outdated) > 0 || len(st.Retired) > 0 {
			suffix = "; run spindle doctor --fix skills (or spindle install)"
		}
		return []Finding{{Info: true, Text: fmt.Sprintf("spindle skills in %s: %s%s", st.Dir, strings.Join(parts, "; "), suffix)}}
	}
}

// SkillsFix returns the `spindle doctor --fix skills` repair that installs or
// updates bundled Spindle skills in ~/.agents/skills/ without clobbering
// unrelated user custom skills.
func SkillsFix(home string) Fix {
	return Fix{
		Name:    "skills",
		Summary: "install or update bundled spindle skills in ~/.agents/skills",
		Run: func(w io.Writer) error {
			plan, err := skills.Install(home)
			if err != nil {
				return err
			}
			for _, line := range plan.Summary {
				fmt.Fprintln(w, line)
			}
			for _, note := range plan.Notes {
				fmt.Fprintln(w, "note: "+note)
			}
			if !plan.NeedsChange {
				fmt.Fprintln(w, "spindle skills already up to date")
			}
			return nil
		},
	}
}
