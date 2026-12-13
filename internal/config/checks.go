package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/pathclass"
)

// Render returns the branch name for a change type and slug.
func (b Branch) Render(typ, slug string) string {
	return RenderTemplate(b.Name, map[string]string{"type": typ, "slug": slug})
}

// placeholderSpan is one closed {name} in a template: the name, and the byte
// range [start, end) of the whole {name}, braces included.
type placeholderSpan struct {
	name       string
	start, end int
}

// scanPlaceholders returns each closed {...} in tmpl, in order. A "{" without
// a closing "}" is literal text.
func scanPlaceholders(tmpl string) []placeholderSpan {
	var spans []placeholderSpan
	for at := 0; ; {
		open := strings.IndexByte(tmpl[at:], '{')
		if open < 0 {
			return spans
		}
		open += at
		end := strings.IndexByte(tmpl[open:], '}')
		if end < 0 {
			return spans
		}
		end += open
		spans = append(spans, placeholderSpan{name: tmpl[open+1 : end], start: open, end: end + 1})
		at = end + 1
	}
}

// RenderTemplate replaces each {name} in tmpl with vars[name]. A name missing
// from vars stays as written.
func RenderTemplate(tmpl string, vars map[string]string) string {
	var sb strings.Builder
	last := 0
	for _, p := range scanPlaceholders(tmpl) {
		sb.WriteString(tmpl[last:p.start])
		if v, ok := vars[p.name]; ok {
			sb.WriteString(v)
		} else {
			sb.WriteString(tmpl[p.start:p.end])
		}
		last = p.end
	}
	sb.WriteString(tmpl[last:])
	return sb.String()
}

// placeholders returns the names inside each closed {...} in tmpl.
func placeholders(tmpl string) []string {
	var names []string
	for _, p := range scanPlaceholders(tmpl) {
		names = append(names, p.name)
	}
	return names
}

// CheckTemplate checks that tmpl is not empty, uses only allowed
// placeholders and contains every required one.
func CheckTemplate(key, tmpl string, allowed, required []string) error {
	if tmpl == "" {
		return fmt.Errorf("%s: template is empty", key)
	}
	used := placeholders(tmpl)
	for _, name := range used {
		if !slices.Contains(allowed, name) {
			braced := make([]string, len(allowed))
			for i, a := range allowed {
				braced[i] = "{" + a + "}"
			}
			return fmt.Errorf("%s: unknown placeholder {%s} (allowed: %s)", key, name, strings.Join(braced, ", "))
		}
	}
	for _, name := range required {
		if !slices.Contains(used, name) {
			return fmt.Errorf("%s: template needs {%s}", key, name)
		}
	}
	return nil
}

// CheckRoleChoice checks a role choice. When override is true the entry
// comes from a [[roles.override]] table and may leave Tier empty.
func CheckRoleChoice(role string, rc RoleChoice, override bool) error {
	if !model.Role(role).Valid() || model.Role(role) == model.RoleController {
		return fmt.Errorf("unknown role %q", role)
	}
	if TierRank(rc.Tier) < 0 && !(override && rc.Tier == "") {
		return fmt.Errorf("roles.%s: tier %q is not one of %s", role, rc.Tier, strings.Join(Tiers(), ", "))
	}
	for _, rung := range rc.EscalateTo {
		if TierRank(rung) < 0 && rung != AdvisorRung {
			return fmt.Errorf("roles.%s: rung %q is not a tier or advisor", role, rung)
		}
	}
	if len(rc.EscalateTo) > 0 && model.Role(role) != model.RoleImplementer && model.Role(role) != model.RoleFixer {
		return fmt.Errorf("%s cannot escalate: escalate_to is only for implementer and fixer", role)
	}
	return nil
}

// CheckTiers checks the tier map of one harness.
func CheckTiers(harness string, tiers map[string]TierModel) error {
	if len(tiers) == 0 {
		return fmt.Errorf("harnesses.%s.tiers: no tier is mapped", harness)
	}
	for _, name := range slices.Sorted(maps.Keys(tiers)) {
		if TierRank(name) < 0 {
			return fmt.Errorf("harnesses.%s.tiers: %q is not one of %s", harness, name, strings.Join(Tiers(), ", "))
		}
		if tiers[name].Model == "" {
			return fmt.Errorf("harnesses.%s.tiers.%s: model is empty", harness, name)
		}
	}
	return nil
}

// CheckSharedHelper checks entry i of processes.shared.
func CheckSharedHelper(i int, h SharedHelper) error {
	if !baseName(h.Helper) {
		return fmt.Errorf("processes.shared[%d]: helper must be an executable base name", i)
	}
	if len(h.Users) == 0 {
		return fmt.Errorf("processes.shared[%d]: users is empty", i)
	}
	for _, u := range h.Users {
		if !baseName(u) {
			return fmt.Errorf("processes.shared[%d]: users must be an executable base name", i)
		}
	}
	return nil
}

// CheckTraits checks the traits of one path class.
func CheckTraits(class string, traits []string) error {
	allowed := []string{pathclass.Docs, pathclass.Schema}
	for _, t := range traits {
		if !slices.Contains(allowed, t) {
			return fmt.Errorf("classes.%s: unknown trait %q (allowed: %s)", class, t, strings.Join(allowed, ", "))
		}
	}
	return nil
}

// CheckInstructionFile checks that name is a plain file base name.
func CheckInstructionFile(name string) error {
	if !baseName(name) || name == "." || name == ".." || strings.Contains(name, `\`) {
		return fmt.Errorf("review.instruction_files: %q must be a file base name", name)
	}
	return nil
}

// baseName reports whether s is non-empty and holds no "/".
func baseName(s string) bool {
	return s != "" && !strings.Contains(s, "/")
}
