package statusline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeUserConfig(t *testing.T, content string) string {
	t.Helper()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	path := filepath.Join(xdg, "spindle", "config.toml")
	if content != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestUserStatuslineValidationAndLookup(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		writeUserConfig(t, "")
		entries, err := UserStatusline()
		if err != nil || len(entries) != 0 {
			t.Fatalf("missing file: entries=%+v err=%v", entries, err)
		}
		embedded, err := StatuslineEmbedded()
		if err != nil || embedded {
			t.Fatalf("missing file embedded=(%v, %v), want (false, nil)", embedded, err)
		}
	})

	t.Run("valid entries and last match wins", func(t *testing.T) {
		settings := filepath.Join(t.TempDir(), "settings.json")
		body := "[statusline]\nembedded = true\n\n" +
			"[[statusline.wrapped]]\nsettings = " + quoteTOML(settings) + "\ncommand = \"echo first\"\n\n" +
			"[[statusline.wrapped]]\nsettings = " + quoteTOML(settings) + "\ncommand = \"echo second\"\n"
		writeUserConfig(t, body)

		entries, err := UserStatusline()
		if err != nil || len(entries) != 2 || entries[1].Command != "echo second" {
			t.Fatalf("UserStatusline = (%+v, %v)", entries, err)
		}
		cmd, ok, err := WrappedCommand(settings)
		if err != nil || !ok || cmd != "echo second" {
			t.Fatalf("WrappedCommand = (%q, %v, %v), want (echo second, true, nil)", cmd, ok, err)
		}
		if _, ok, err := WrappedCommand(filepath.Join(t.TempDir(), "other.json")); err != nil || ok {
			t.Fatalf("unmatched WrappedCommand = (%v, %v), want (false, nil)", ok, err)
		}
		embedded, err := StatuslineEmbedded()
		if err != nil || !embedded {
			t.Fatalf("StatuslineEmbedded = (%v, %v), want (true, nil)", embedded, err)
		}
	})

	t.Run("non-absolute settings rejected", func(t *testing.T) {
		writeUserConfig(t, "[[statusline.wrapped]]\nsettings = \"relative/settings.json\"\ncommand = \"echo hi\"\n")
		if _, err := UserStatusline(); err == nil || !strings.Contains(err.Error(), "absolute path") {
			t.Fatalf("non-absolute settings: err = %v, want absolute-path error", err)
		}
	})

	t.Run("empty command rejected", func(t *testing.T) {
		settings := filepath.Join(t.TempDir(), "settings.json")
		writeUserConfig(t, "[[statusline.wrapped]]\nsettings = "+quoteTOML(settings)+"\ncommand = \"\"\n")
		if _, err := UserStatusline(); err == nil || !strings.Contains(err.Error(), "command is empty") {
			t.Fatalf("empty command: err = %v, want empty-command error", err)
		}
	})

	t.Run("malformed TOML rejected", func(t *testing.T) {
		writeUserConfig(t, "[[statusline.wrapped]\ncommand = \"echo hi\"\n")
		if _, err := UserStatusline(); err == nil {
			t.Fatalf("malformed TOML: err = nil, want error")
		}
		if _, err := StatuslineEmbedded(); err == nil {
			t.Fatalf("malformed TOML StatuslineEmbedded: err = nil, want error")
		}
	})
}

func quoteTOML(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
