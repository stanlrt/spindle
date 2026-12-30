package session

import (
	"errors"
	"fmt"
	"testing"
)

func TestSetupErrorIsFoundAndNamesTheFix(t *testing.T) {
	err := fmt.Errorf("start: %w", &SetupError{Reason: "the folder is not trusted", Fix: "run fake trust"})
	var setup *SetupError
	if !errors.As(err, &setup) {
		t.Fatalf("%v is no *SetupError", err)
	}
	if got, want := setup.Error(), "the folder is not trusted; run fake trust"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestStatesHaveTheirOwnNames(t *testing.T) {
	seen := map[string]State{State(0).String(): 0}
	for s := Working; s <= Missing; s++ {
		if other, ok := seen[s.String()]; ok {
			t.Errorf("states %d and %d are both called %q", other, s, s)
		}
		seen[s.String()] = s
	}
}
