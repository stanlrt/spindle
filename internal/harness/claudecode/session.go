package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// SessionDir reads the statusline stdin JSON: workspace.current_dir, else cwd;
// only an absolute path to an existing directory counts.
func SessionDir(stdin []byte) (string, bool) {
	var in struct {
		CWD       string `json:"cwd"`
		Workspace struct {
			CurrentDir string `json:"current_dir"`
		} `json:"workspace"`
	}
	if json.Unmarshal(stdin, &in) != nil {
		return "", false
	}
	for _, p := range []string{in.Workspace.CurrentDir, in.CWD} {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p, true
		}
	}
	return "", false
}
