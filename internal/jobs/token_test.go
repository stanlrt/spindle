package jobs

import "testing"

func TestTimevalTokenIsExact(t *testing.T) {
	if got := timevalToken(1700000000, 42); got != "1700000000.000042" {
		t.Errorf("token %q", got)
	}
	if timevalToken(5, 123456) == timevalToken(5, 123457) {
		t.Error("tokens one microsecond apart are equal")
	}
}

func TestFiletimeTokenJoinsBothHalves(t *testing.T) {
	if got := filetimeToken(1, 2); got != "4294967298" {
		t.Errorf("token %q, want 4294967298", got)
	}
	if filetimeToken(0x01d9, 5) == filetimeToken(0x01d9, 6) {
		t.Error("creation times 100 ns apart give equal tokens")
	}
	if filetimeToken(0, 1) == filetimeToken(1, 0) {
		t.Error("halves are not distinguished")
	}
}
