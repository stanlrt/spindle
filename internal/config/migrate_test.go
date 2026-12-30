package config

import (
	"reflect"
	"testing"
)

func migrateFixtures() (cc, cx map[string]TierModel) {
	cc = map[string]TierModel{
		TierFast:   {Model: "haiku"},
		TierMid:    {Model: "sonnet"},
		TierStrong: {Model: "opus"},
	}
	cx = map[string]TierModel{
		TierFast:   {Model: "gpt-6.1-terra", Effort: "high"},
		TierMid:    {Model: "gpt-6.2-sol", Effort: "high"},
		TierStrong: {Model: "gpt-6.2-sol", Effort: "max"},
	}
	return cc, cx
}

func TestLegacyTier(t *testing.T) {
	cc, cx := migrateFixtures()
	tests := []struct {
		name   string
		tiers  map[string]TierModel
		model  string
		effort string
		want   string
	}{
		{"cc haiku", cc, "haiku", "", TierFast},
		{"cc opus", cc, "opus", "", TierStrong},
		{"cx sol max", cx, "gpt-6.2-sol", "max", TierStrong},
		{"cx sol high", cx, "gpt-6.2-sol", "high", TierMid},
		{"cx sol no effort", cx, "gpt-6.2-sol", "", TierStrong},
		{"cx terra medium", cx, "gpt-6.1-terra", "medium", TierFast},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := legacyTier("h", tt.tiers, tt.model, tt.effort)
			if err != nil {
				t.Fatalf("legacyTier: %v", err)
			}
			if got != tt.want {
				t.Errorf("legacyTier = %q, want %q", got, tt.want)
			}
		})
	}
	_, err := legacyTier("h", cc, "gpt-x", "")
	want := `model "gpt-x" is in no tier (known: fast=haiku, mid=sonnet, strong=opus); add it to [harnesses.h.tiers] or use a tier name`
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestMigrateChoice(t *testing.T) {
	cc, cx := migrateFixtures()
	tests := []struct {
		name  string
		tiers map[string]TierModel
		in    legacyChoice
		want  RoleChoice
	}{
		{"escalation mapped", cc,
			legacyChoice{Model: "haiku", EscalateTo: []string{"advisor", "sonnet", "opus"}},
			RoleChoice{Tier: TierFast, EscalateTo: []string{"advisor", TierMid, TierStrong}}},
		{"effort differs kept", cx,
			legacyChoice{Model: "gpt-6.1-terra", Effort: "medium"},
			RoleChoice{Tier: TierFast, Effort: "medium"}},
		{"effort equal dropped", cx,
			legacyChoice{Model: "gpt-6.2-sol", Effort: "max"},
			RoleChoice{Tier: TierStrong}},
		{"no model", cc,
			legacyChoice{EscalateTo: []string{"sonnet"}},
			RoleChoice{EscalateTo: []string{TierMid}}},
		{"empty escalate kept", cc,
			legacyChoice{Model: "sonnet", EscalateTo: []string{}},
			RoleChoice{Tier: TierMid, EscalateTo: []string{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := migrateChoice("h", tt.tiers, tt.in)
			if err != nil {
				t.Fatalf("migrateChoice: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("migrateChoice = %#v, want %#v", got, tt.want)
			}
		})
	}
	if _, err := migrateChoice("h", cc, legacyChoice{Model: "haiku", EscalateTo: []string{"gpt-x"}}); err == nil {
		t.Error("unknown rung model: want error")
	}
	if _, err := migrateChoice("h", cc, legacyChoice{Model: "gpt-x"}); err == nil {
		t.Error("unknown model: want error")
	}
}

func TestMigrateRungAndContain(t *testing.T) {
	cc, _ := migrateFixtures()
	for in, want := range map[string]string{"advisor": "advisor", "mid": "mid", "opus": "strong"} {
		got, err := migrateRung("h", cc, in)
		if err != nil || got != want {
			t.Errorf("migrateRung(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	yes, no := true, false
	for _, tt := range []struct {
		in   *bool
		want string
	}{{nil, "auto"}, {&yes, "on"}, {&no, "off"}} {
		if got := legacyContain(tt.in); got != tt.want {
			t.Errorf("legacyContain = %q, want %q", got, tt.want)
		}
	}
}
