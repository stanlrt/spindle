package nudge

import (
	"strings"
	"testing"
	"time"
)

func TestRoleValidationAndAllowance(t *testing.T) {
	tests := []struct {
		role   Role
		valid  bool
		allows bool
	}{
		{RoleOrchestrator, true, true},
		{RoleBuilder, true, false},
		{RoleReviewer, true, false},
		{Role(""), false, false},
		{Role("admin"), false, false},
	}
	for _, tc := range tests {
		if got := tc.role.Valid(); got != tc.valid {
			t.Errorf("Role(%q).Valid() = %v, want %v", tc.role, got, tc.valid)
		}
		if got := tc.role.AllowsNudge(); got != tc.allows {
			t.Errorf("Role(%q).AllowsNudge() = %v, want %v", tc.role, got, tc.allows)
		}
	}
}

func TestEnumValidators(t *testing.T) {
	for _, k := range []Kind{KindNone, KindReadNudge, KindEditReminder} {
		if !k.Valid() {
			t.Errorf("Kind(%q).Valid() = false, want true", k)
		}
	}
	if Kind("block").Valid() {
		t.Error("unknown Kind(\"block\") should not be valid")
	}

	for _, k := range []ObservationKind{ObsRead, ObsCommand, ObsWeb, ObsEdit, ObsDelegate, ObsUserMessage} {
		if !k.Valid() {
			t.Errorf("ObservationKind(%q).Valid() = false, want true", k)
		}
	}
	if ObservationKind("unknown").Valid() {
		t.Error("unknown ObservationKind should not be valid")
	}

	for _, k := range []EventKind{EventReadNudge, EventEditReminder, EventDelegatedAfterNudge, EventNudgeOutcome} {
		if !k.Valid() {
			t.Errorf("EventKind(%q).Valid() = false, want true", k)
		}
	}
	if EventKind("unknown").Valid() {
		t.Error("unknown EventKind should not be valid")
	}
}

func TestDefaultConfig(t *testing.T) {
	orch := DefaultConfig(RoleOrchestrator)
	if orch.Role != RoleOrchestrator || orch.NudgeTokens != DefaultNudgeTokens || !orch.WarnProductEdit {
		t.Fatalf("DefaultConfig(orchestrator) = %+v, want role=orchestrator, nudge_tokens=%d, warn_product_edit=true", orch, DefaultNudgeTokens)
	}
	if err := orch.Validate(); err != nil {
		t.Fatalf("DefaultConfig(orchestrator).Validate() unexpected error: %v", err)
	}

	for _, role := range []Role{RoleBuilder, RoleReviewer} {
		cfg := DefaultConfig(role)
		if cfg.Role != role || cfg.NudgeTokens != 0 || cfg.WarnProductEdit {
			t.Errorf("DefaultConfig(%q) = %+v, want disabled nudge config", role, cfg)
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("DefaultConfig(%q).Validate() unexpected error: %v", role, err)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	validCases := []Config{
		{Role: RoleOrchestrator, NudgeTokens: DefaultNudgeTokens, WarnProductEdit: true, ExcludedGlobs: []string{"docs/notes/**", "plans/*.md"}},
		{Role: RoleOrchestrator, NudgeTokens: 0, WarnProductEdit: true},
		{Role: RoleOrchestrator, NudgeTokens: -1},
		{Role: RoleBuilder, NudgeTokens: 20000, WarnProductEdit: true},
		{Role: RoleReviewer, NudgeTokens: 20000, WarnProductEdit: true},
	}
	for i, cfg := range validCases {
		if err := cfg.Validate(); err != nil {
			t.Errorf("validCases[%d] (%+v) Validate() = %v, want nil", i, cfg, err)
		}
	}

	invalidCases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"empty role", Config{}, "unknown role"},
		{"unknown role", Config{Role: Role("lead")}, "unknown role"},
		{"negative lock wait", Config{Role: RoleOrchestrator, LockWait: -time.Second}, "lock wait"},
		{"empty glob", Config{Role: RoleOrchestrator, ExcludedGlobs: []string{""}}, "invalid excluded glob"},
		{"escaping glob", Config{Role: RoleOrchestrator, ExcludedGlobs: []string{"../outside/**"}}, "invalid excluded glob"},
		{"negated glob", Config{Role: RoleOrchestrator, ExcludedGlobs: []string{"!docs/**"}}, "invalid excluded glob"},
		{"brace glob", Config{Role: RoleOrchestrator, ExcludedGlobs: []string{"docs/{a,b}.md"}}, "invalid excluded glob"},
		{"malformed bracket glob", Config{Role: RoleOrchestrator, ExcludedGlobs: []string{"docs/[unclosed"}}, "invalid excluded glob"},
		{"backslash separator glob", Config{Role: RoleOrchestrator, ExcludedGlobs: []string{`docs\notes\**`}}, "invalid excluded glob"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Validate() = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}
