package taskcli

import (
	"bytes"
	"os"
	"testing"
)

func TestOnlyATerminalHasAWidth(t *testing.T) {
	t.Setenv("COLUMNS", "42")
	file, err := os.Create(t.TempDir() + "/out")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	device, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0) // a device, as a terminal is
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	if a, b := widthOf(&bytes.Buffer{}), widthOf(file); a != 0 || b != 0 {
		t.Errorf("a buffer has the width %d, a file %d", a, b)
	}
	if n := widthOf(device); n != 42 {
		t.Errorf("with COLUMNS=42: %d", n)
	}
	t.Setenv("COLUMNS", "")
	if n := widthOf(device); n != 0 {
		t.Errorf("a device without a size has the width %d", n)
	}
}
