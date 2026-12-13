package config

import (
	"fmt"
	"strings"
)

// legacyChoice is an old [models.<harness>] value: a model name, or a table.
type legacyChoice struct {
	Model      string   `toml:"model"`
	Effort     string   `toml:"effort"`
	EscalateTo []string `toml:"escalate_to"`
}

// legacyTier maps an old model name to a tier of tiers. A tier whose model
// and effort both match wins (weakest first); else the strongest tier whose
// model matches. A model in no tier is an error.
func legacyTier(tiers map[string]TierModel, modelName, effort string) (string, error) {
	for _, name := range Tiers() {
		if tm, ok := tiers[name]; ok && tm.Model == modelName && tm.Effort == effort {
			return name, nil
		}
	}
	all := Tiers()
	for i := len(all) - 1; i >= 0; i-- {
		if tm, ok := tiers[all[i]]; ok && tm.Model == modelName {
			return all[i], nil
		}
	}
	var known []string
	for _, name := range all {
		if tm, ok := tiers[name]; ok {
			known = append(known, name+"="+tm.Model)
		}
	}
	return "", fmt.Errorf("model %q is in no tier (known: %s); add it to [harnesses.<h>.tiers] or use a tier name",
		modelName, strings.Join(known, ", "))
}

// migrateChoice translates a whole old choice. An empty Model gives an empty
// Tier (an override that sets only effort or escalate_to). The effort is
// kept only when it differs from the chosen tier's effort. EscalateTo keeps
// nil vs empty.
func migrateChoice(tiers map[string]TierModel, lc legacyChoice) (RoleChoice, error) {
	var rc RoleChoice
	if lc.Model != "" {
		tier, err := legacyTier(tiers, lc.Model, lc.Effort)
		if err != nil {
			return RoleChoice{}, err
		}
		rc.Tier = tier
	}
	if lc.Effort != "" && (rc.Tier == "" || tiers[rc.Tier].Effort != lc.Effort) {
		rc.Effort = lc.Effort
	}
	if lc.EscalateTo != nil {
		rc.EscalateTo = make([]string, 0, len(lc.EscalateTo))
		for _, rung := range lc.EscalateTo {
			m, err := migrateRung(tiers, rung)
			if err != nil {
				return RoleChoice{}, fmt.Errorf("escalate_to: %w", err)
			}
			rc.EscalateTo = append(rc.EscalateTo, m)
		}
	}
	return rc, nil
}

// migrateRung translates one rung: "advisor" and tier names stay; a model
// name maps through legacyTier with no effort.
func migrateRung(tiers map[string]TierModel, rung string) (string, error) {
	if rung == AdvisorRung || TierRank(rung) >= 0 {
		return rung, nil
	}
	return legacyTier(tiers, rung, "")
}

// legacyContain maps the old [machine] systemd_scope to [machine] contain.
func legacyContain(systemdScope *bool) string {
	switch {
	case systemdScope == nil:
		return "auto"
	case *systemdScope:
		return "on"
	default:
		return "off"
	}
}
