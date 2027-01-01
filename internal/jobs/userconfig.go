package jobs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

// UserConfigFile returns the path of the user config file:
// $XDG_CONFIG_HOME/spindle/config.toml, falling back to
// ~/.config/spindle/config.toml.
func UserConfigFile() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("config: find home: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "spindle", "config.toml"), nil
}

// UserMinFreeDiskMB returns machine.min_free_disk_mb from the user config file
// and the file's path. set is false when the file or the key is missing.
func UserMinFreeDiskMB() (mb int, set bool, path string, err error) {
	path, err = UserConfigFile()
	if err != nil {
		return 0, false, "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, path, nil
	}
	if err != nil {
		return 0, false, path, fmt.Errorf("config: read %s: %w", path, err)
	}
	var l struct {
		Machine struct {
			MinFreeDiskMB *int `toml:"min_free_disk_mb"`
		} `toml:"machine"`
	}
	if _, err := toml.Decode(string(data), &l); err != nil {
		return 0, false, path, fmt.Errorf("%s: %w", path, err)
	}
	if l.Machine.MinFreeDiskMB == nil {
		return 0, false, path, nil
	}
	if *l.Machine.MinFreeDiskMB <= 0 {
		return 0, false, path, fmt.Errorf("%s: machine.min_free_disk_mb must be positive, got %d", path, *l.Machine.MinFreeDiskMB)
	}
	return *l.Machine.MinFreeDiskMB, true, path, nil
}
