package config

import (
	"reflect"
	"testing"
)

func TestConfigPlanLimits(t *testing.T) {
	setUser(t, "")
	root := repoWith(t, "[commit]\ntypes = [\"feat\", \"build\"]\n")
	cfg, _ := mustLoad(t, root)

	l := cfg.PlanLimits()
	if l.MaxDepth != cfg.Thresholds.MaxDepth {
		t.Errorf("MaxDepth = %d, want %d", l.MaxDepth, cfg.Thresholds.MaxDepth)
	}
	if l.MaxChildren != cfg.Thresholds.MaxChildren {
		t.Errorf("MaxChildren = %d, want %d", l.MaxChildren, cfg.Thresholds.MaxChildren)
	}
	if l.MaxLeaves != cfg.Thresholds.MaxLeaves {
		t.Errorf("MaxLeaves = %d, want %d", l.MaxLeaves, cfg.Thresholds.MaxLeaves)
	}
	if l.Vocab == nil {
		t.Fatal("Vocab is nil")
	}
	if want := []string{"feat", "build"}; !reflect.DeepEqual(l.Vocab.Types, want) {
		t.Fatalf("Vocab.Types = %v, want %v", l.Vocab.Types, want)
	}

	l.Vocab.Types[0] = "changed"
	if want := []string{"feat", "build"}; !reflect.DeepEqual(cfg.Commit.Types, want) {
		t.Errorf("Commit.Types = %v after mutating PlanLimits copy, want %v", cfg.Commit.Types, want)
	}
}
