package admit

import (
	"path/filepath"
	"strings"
)

// maxFamilyTokens bounds the length of a family name.
const maxFamilyTokens = 3

// Family returns the deterministic command family of argv: the command's base
// name plus up to two following words, with flags (and their values), paths
// and leading NAME=value assignments left out.
func Family(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	tokens := argv
	switch shellBase(argv[0]) {
	case "sh", "bash", "zsh", "dash":
		if len(argv) >= 3 && argv[1] == "-c" {
			tokens = cutAtOperator(strings.Fields(argv[2]))
		}
	}
	for len(tokens) > 0 && isAssignment(tokens[0]) {
		tokens = tokens[1:]
	}
	if len(tokens) == 0 {
		return ""
	}
	out := []string{shellBase(tokens[0])}
	rest := tokens[1:]
	for i := 0; i < len(rest) && len(out) < maxFamilyTokens; i++ {
		t := rest[i]
		switch {
		case strings.HasPrefix(t, "-"):
			if !strings.Contains(t, "=") {
				i++ // the flag's value
			}
		case strings.ContainsAny(t, "/.") || strings.HasPrefix(t, "~"):
		default:
			out = append(out, t)
		}
	}
	return strings.Join(out, " ")
}

func shellBase(s string) string {
	s = strings.ReplaceAll(s, `\`, "/")
	return strings.TrimSuffix(filepath.Base(s), ".exe")
}

func cutAtOperator(tokens []string) []string {
	for i, t := range tokens {
		switch t {
		case "&&", "||", ";", "|":
			return tokens[:i]
		}
	}
	return tokens
}

// isAssignment reports whether t is a NAME=value environment assignment.
func isAssignment(t string) bool {
	name, _, ok := strings.Cut(t, "=")
	if !ok || name == "" {
		return false
	}
	for i, r := range name {
		letter := r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !(letter || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
