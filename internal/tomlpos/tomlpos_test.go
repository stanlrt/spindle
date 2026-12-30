package tomlpos

import (
	"errors"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestLocate(t *testing.T) {
	var v struct {
		N int `toml:"n"`
	}
	_, err := toml.Decode("a = 1\nn = \"x\"\n", &v)
	p, ok := Locate(err)
	if !ok || !p.Typed || p.Line != 2 || p.Key != "n" || p.Msg == "" {
		t.Errorf("type error: %+v ok=%v err=%v", p, ok, err)
	}
	_, err = toml.Decode("a = = 1\n", &v)
	p, ok = Locate(err)
	if !ok || p.Typed || p.Line != 1 {
		t.Errorf("syntax error: %+v ok=%v", p, ok)
	}
	if _, ok := Locate(errors.New("boom")); ok {
		t.Error("plain error located")
	}
}

func TestKeyLine(t *testing.T) {
	lines := []string{"# c", "a = 1", "  \"b\" = 2", "[t]", "[[ u ]]"}
	for key, want := range map[string]int{"a": 2, "b": 3, "t": 4, "u": 5, "z": 0, "ab": 0} {
		if got := KeyLine(lines, key); got != want {
			t.Errorf("KeyLine(%q) = %d, want %d", key, got, want)
		}
	}
}

func TestSplitFrontMatter(t *testing.T) {
	if end, err := SplitFrontMatter([]string{"+++", "a = 1", " +++ ", "x"}); err != nil || end != 2 {
		t.Errorf("end=%d err=%v", end, err)
	}
	if _, err := SplitFrontMatter([]string{"x"}); !errors.Is(err, ErrMissing) {
		t.Errorf("err=%v", err)
	}
	if _, err := SplitFrontMatter([]string{"+++", "a"}); !errors.Is(err, ErrUnterminated) {
		t.Errorf("err=%v", err)
	}
}
