package fuzz

import (
	"bytes"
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
	if n, d := Budget(100, 10, false); n != 100 || d != 0 {
		t.Fatalf("Budget = %d, %v; want 100, 0", n, d)
	}
	if n, _ := Budget(100, 10, true); n != 10 {
		t.Fatalf("short Budget = %d, want 10", n)
	}
	t.Setenv("SPINDLE_FUZZ_SEEDS", "7")
	t.Setenv("SPINDLE_FUZZ_BUDGET", "5s")
	if n, d := Budget(100, 10, true); n != 7 || d != 5*time.Second {
		t.Fatalf("Budget with env = %d, %v; want 7, 5s", n, d)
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
