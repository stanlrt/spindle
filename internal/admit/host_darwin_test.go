//go:build darwin

package admit

import "testing"

func TestParseVMStat(t *testing.T) {
	out := "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free:                               1000.\nPages active:                             5000.\nPages inactive:                           500.\n"
	if got, want := parseVMStat(out), int64(1500*16384/1024); got != want {
		t.Fatalf("parseVMStat = %d, want %d", got, want)
	}
	if got := parseVMStat("nothing"); got != -1 {
		t.Fatalf("no pages = %d", got)
	}
}
