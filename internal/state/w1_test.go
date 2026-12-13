package state

import (
	"errors"
	"testing"
)

func TestCreateRunDoesNotMakeCurrent(t *testing.T) {
	root := t.TempDir()
	s, err := CreateRun(root, newRunState("20261213-093000-held"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Active(root); !errors.Is(err, ErrNoRun) {
		t.Fatalf("a created run is current: %v", err)
	}
	if err := s.MakeCurrent(); err != nil {
		t.Fatal(err)
	}
	got, err := Active(root)
	if err != nil || got.Dir != s.Dir {
		t.Errorf("active = %+v, %v", got, err)
	}
}

func TestArchivedAndValidRunID(t *testing.T) {
	if !Archived("task-1/implement"+ArchiveMarker+"2") || Archived("task-1/implement") {
		t.Error("Archived")
	}
	for id, want := range map[string]bool{"a-b": true, "": false, ".": false, "..": false, "a/b": false, `a\b`: false} {
		if ValidRunID(id) != want {
			t.Errorf("ValidRunID(%q) != %v", id, want)
		}
	}
}
