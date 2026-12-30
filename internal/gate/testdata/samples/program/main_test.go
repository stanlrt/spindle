package main

import "testing"

func TestTotal(t *testing.T) {
	if got := total([]int{2, 3, 5}); got != 10 {
		t.Errorf("total = %d, want 10", got)
	}
}
