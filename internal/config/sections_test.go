package config

import (
	"reflect"
	"testing"
)

func TestTierRank(t *testing.T) {
	if got := Tiers(); !reflect.DeepEqual(got, []string{"fast", "mid", "strong"}) {
		t.Fatalf("Tiers() = %v", got)
	}
	for name, want := range map[string]int{
		"fast": 0, "mid": 1, "strong": 2, "advisor": -1, "opus": -1, "": -1,
	} {
		if got := TierRank(name); got != want {
			t.Errorf("TierRank(%q) = %d, want %d", name, got, want)
		}
	}
}

func TestShellArgv(t *testing.T) {
	for goos, want := range map[string][]string{
		"linux": {"sh", "-c"}, "darwin": {"sh", "-c"}, "windows": {"cmd", "/C"},
	} {
		if got := (Commands{}).ShellArgv(goos); !reflect.DeepEqual(got, want) {
			t.Errorf("ShellArgv(%q) = %v, want %v", goos, got, want)
		}
	}
	c := Commands{Shell: []string{"bash", "-lc"}}
	got := c.ShellArgv("windows")
	if !reflect.DeepEqual(got, []string{"bash", "-lc"}) {
		t.Fatalf("ShellArgv = %v", got)
	}
	got[0] = "zsh"
	if c.Shell[0] != "bash" {
		t.Errorf("ShellArgv returned the backing slice")
	}
}
