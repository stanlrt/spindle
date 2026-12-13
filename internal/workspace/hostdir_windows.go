//go:build windows

package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// tmpRoot exists only so the shared test file compiles on Windows; HostDir
// does not use it here.
var tmpRoot string

// HostDir returns the host-wide spindle state dir, creating it with mode
// 0700: /tmp/spindle-<uid> on unix, %LOCALAPPDATA%\spindle on Windows.
func HostDir() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		return "", errors.New("workspace: LOCALAPPDATA is not set")
	}
	dir := filepath.Join(base, "spindle")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("workspace: create %s: %w", dir, err)
	}
	return dir, nil
}
