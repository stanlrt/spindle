package taskcli

import (
	"io"
	"os"
	"strconv"
)

// widthOf is the number of cells in a line of the terminal behind w, or 0 when
// w is no terminal or does not tell. Like for the statusline, COLUMNS counts
// first.
func widthOf(w io.Writer) int {
	f, ok := w.(*os.File)
	if !ok {
		return 0
	}
	if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return 0
	}
	if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n > 0 {
		return n
	}
	return cells(f)
}
