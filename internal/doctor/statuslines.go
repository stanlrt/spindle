package doctor

import (
	agyharness "github.com/stanlrt/spindle/internal/harness/agy"
	codexharness "github.com/stanlrt/spindle/internal/harness/codex"
)

// AgyStatuslineChecks inspects agy's statusline wiring and emits ok/info
// findings (silent when agy is not installed and its config dir is absent).
func AgyStatuslineChecks(getenv func(string) string, home string, lookPath func(string) (string, error)) Check {
	return func(string) []Finding {
		st := agyharness.CheckStatusline(agyharness.StatuslineOptions{
			Getenv:   getenv,
			Home:     home,
			LookPath: lookPath,
		})
		if st.Skipped {
			return nil
		}
		if st.Configured {
			return []Finding{{Text: "agy statusline configured (" + st.Detail + ")"}}
		}
		return []Finding{{Info: true, Text: "agy statusline: " + st.Detail + "; run spindle install"}}
	}
}

// CodexStatuslineChecks inspects Codex's statusline MCP provider wiring and
// emits ok/info findings (silent when codex is not installed and CODEX_HOME is absent).
func CodexStatuslineChecks(getenv func(string) string, home string, lookPath func(string) (string, error)) Check {
	return func(string) []Finding {
		st := codexharness.CheckStatusline(codexharness.StatuslineOptions{
			Getenv:   getenv,
			Home:     home,
			LookPath: lookPath,
		})
		if st.Skipped {
			return nil
		}
		if st.Configured {
			return []Finding{{Text: "codex statusline configured (" + st.Detail + ")"}}
		}
		return []Finding{{Info: true, Text: "codex statusline: " + st.Detail + "; run spindle install"}}
	}
}
