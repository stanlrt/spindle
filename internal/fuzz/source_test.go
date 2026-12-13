package fuzz

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSourceZeroAfterEnd(t *testing.T) {
	s := NewSource([]byte{7})
	if got := s.Intn(10); got != 7 {
		t.Fatalf("Intn(10) = %d, want 7", got)
	}
	for i := 0; i < 5; i++ {
		if got := s.Intn(10); got != 0 {
			t.Fatalf("read %d past the end = %d, want 0", i, got)
		}
		if s.Chance(99) {
			t.Fatal("Chance(99) past the end = true, want false")
		}
	}
	if s.Used() != 1 {
		t.Fatalf("Used = %d, want 1", s.Used())
	}
}

func TestSourceIntnRange(t *testing.T) {
	s := NewSource(Script(3, 4096))
	for i := 0; i < 500; i++ {
		for _, n := range []int{1, 2, 7, 100, 300} {
			if v := s.Intn(n); v < 0 || v >= n {
				t.Fatalf("Intn(%d) = %d", n, v)
			}
		}
	}
	if NewSource(nil).Intn(0) != 0 || NewSource([]byte{9}).Intn(-1) != 0 {
		t.Fatal("Intn(n <= 0) must be 0")
	}
}

func TestScriptDeterministic(t *testing.T) {
	if !bytes.Equal(Script(1, 64), Script(1, 64)) || bytes.Equal(Script(1, 64), Script(2, 64)) {
		t.Fatal("Script must depend on the seed only")
	}
}

func TestBudgetEnv(t *testing.T) {
	t.Setenv("SPINDLE_FUZZ_SEEDS", "")
	t.Setenv("SPINDLE_FUZZ_BUDGET", "")
	if n, d, err := Budget(100, 10, false); n != 100 || d != 0 || err != nil {
		t.Fatalf("Budget = %d, %v, %v; want 100, 0", n, d, err)
	}
	if n, _, _ := Budget(100, 10, true); n != 10 {
		t.Fatalf("short Budget = %d, want 10", n)
	}
	t.Setenv("SPINDLE_FUZZ_SEEDS", "7")
	t.Setenv("SPINDLE_FUZZ_BUDGET", "5s")
	if n, d, err := Budget(100, 10, true); n != 7 || d != 5*time.Second || err != nil {
		t.Fatalf("Budget with env = %d, %v, %v; want 7, 5s", n, d, err)
	}
	for _, c := range [][2]string{{"0", ""}, {"-3", ""}, {"x", ""}, {"", "soon"}, {"", "-1s"}} {
		t.Setenv("SPINDLE_FUZZ_SEEDS", c[0])
		t.Setenv("SPINDLE_FUZZ_BUDGET", c[1])
		if _, _, err := Budget(100, 10, false); err == nil {
			t.Errorf("Budget with SEEDS=%q BUDGET=%q: want an error", c[0], c[1])
		}
	}
}

// Past one byte, Intn reads two bytes big endian.
func TestSourceIntnTwoBytes(t *testing.T) {
	if got := NewSource([]byte{0x01, 0x02}).Intn(1000); got != 0x0102%1000 {
		t.Fatalf("Intn(1000) = %d, want %d", got, 0x0102%1000)
	}
}

func TestReadCorpusRejects(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadCorpus(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file must be an error")
	}
	for i, body := range []string{
		"[]byte(\"x\")\n",
		corpusHeader + "\n",
		corpusHeader + "\nstring(\"x\")\n",
		corpusHeader + "\n[]byte(x)\n",
		corpusHeader + "\n[]byte(\"x\")\n[]byte(\"y\")\n",
	} {
		p := filepath.Join(dir, fmt.Sprint(i))
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadCorpus(p); err == nil {
			t.Errorf("ReadCorpus(%q): want an error", body)
		}
	}
}

func TestCorpusRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "FuzzX", "seed-1")
	want := Script(9, 40)
	if err := WriteCorpus(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCorpus(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("ReadCorpus = %x, %v; want %x", got, err, want)
	}
}
