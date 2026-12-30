//go:build !linux && !darwin

package taskcli

import "os"

// cells is not known on this system. COLUMNS may tell the width.
func cells(*os.File) int { return 0 }
