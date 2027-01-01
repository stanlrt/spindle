package statusline

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/jobs"
)

// WrappedStatusline records a user statusline command wrapped by `spindle install`.
type WrappedStatusline struct {
	Settings string `toml:"settings"`
	Command  string `toml:"command"`
}

type layerStatusline struct {
	Embedded bool                `toml:"embedded"`
	Wrapped  []WrappedStatusline `toml:"wrapped"`
}

// UserFile returns the path of the user config file:
// $XDG_CONFIG_HOME/spindle/config.toml, falling back to
// ~/.config/spindle/config.toml.
func UserFile() (string, error) {
	return jobs.UserConfigFile()
}

// WrappedCommand returns the command of the last user-file
// [[statusline.wrapped]] entry for settings. ok is false when there is none;
// err is the error reading the user file.
func WrappedCommand(settings string) (command string, ok bool, err error) {
	entries, err := UserStatusline()
	if err != nil {
		return "", false, err
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Settings == settings {
			return entries[i].Command, true, nil
		}
	}
	return "", false, nil
}

// UserStatusline returns the [[statusline.wrapped]] entries of the user file
// in file order; readers take the last match. A missing file returns nil, nil.
func UserStatusline() ([]WrappedStatusline, error) {
	sl, path, err := userStatuslineLayer()
	if err != nil {
		return nil, err
	}
	for i, e := range sl.Wrapped {
		if !filepath.IsAbs(e.Settings) {
			return nil, fmt.Errorf("%s: statusline.wrapped[%d]: settings must be an absolute path", path, i)
		}
		if e.Command == "" {
			return nil, fmt.Errorf("%s: statusline.wrapped[%d]: command is empty", path, i)
		}
	}
	return sl.Wrapped, nil
}

// StatuslineEmbedded reports statusline.embedded in the user file: the user's
// own status line already embeds the spindle segment. A missing file or an
// absent key returns false, nil.
func StatuslineEmbedded() (bool, error) {
	sl, _, err := userStatuslineLayer()
	if err != nil {
		return false, err
	}
	return sl.Embedded, nil
}

func userStatuslineLayer() (layerStatusline, string, error) {
	path, err := UserFile()
	if err != nil {
		return layerStatusline{}, "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return layerStatusline{}, path, nil
	}
	if err != nil {
		return layerStatusline{}, path, fmt.Errorf("config: read %s: %w", path, err)
	}
	var l struct {
		Statusline layerStatusline `toml:"statusline"`
	}
	if _, err := toml.Decode(string(data), &l); err != nil {
		return layerStatusline{}, path, fmt.Errorf("%s: %w", path, err)
	}
	return l.Statusline, path, nil
}
