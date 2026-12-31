package nudge

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/stanlrt/spindle/internal/glob"
)

// ObservationKind identifies the kind of tool or turn event observed for a
// session.
type ObservationKind string

const (
	ObsRead        ObservationKind = "read"
	ObsCommand     ObservationKind = "command"
	ObsWeb         ObservationKind = "web"
	ObsEdit        ObservationKind = "edit"
	ObsDelegate    ObservationKind = "delegate"
	ObsUserMessage ObservationKind = "user_message"
)

// Valid reports whether k is a known ObservationKind.
func (k ObservationKind) Valid() bool {
	switch k {
	case ObsRead, ObsCommand, ObsWeb, ObsEdit, ObsDelegate, ObsUserMessage:
		return true
	}
	return false
}

// Observation describes a single tool output, edit, delegation, or user turn
// boundary seen by the nudge engine.
type Observation struct {
	Kind             ObservationKind
	Path             string
	Command          string
	Content          string
	Bytes            int
	IsSubagentResult bool
}

// NormalizePath cleans a path into a slash-separated form. When repoRoot is
// non-empty and p is an absolute path inside repoRoot, it is converted to a
// repo-relative path first. Empty or whitespace-only paths return "".
func NormalizePath(repoRoot, p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	candidate := trimmed
	if repoRoot != "" && filepath.IsAbs(candidate) {
		if rel, err := filepath.Rel(repoRoot, candidate); err == nil && !escapesRepo(rel) {
			candidate = rel
		}
	}
	slash := strings.ReplaceAll(candidate, "\\", "/")
	return path.Clean(slash)
}

func escapesRepo(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// isSpindleOwnedPath reports whether a cleaned slash-separated path is
// .spindle.toml or lies inside docs/spindle/** or .spindle/**.
func isSpindleOwnedPath(clean string) bool {
	if clean == "" || clean == "." {
		return false
	}
	return clean == ".spindle.toml" ||
		clean == "docs/spindle" ||
		strings.HasPrefix(clean, "docs/spindle/") ||
		clean == ".spindle" ||
		strings.HasPrefix(clean, ".spindle/")
}

// IsExcludedPath reports whether p is excluded from the orchestrator's read
// token budget. Built-in exclusions cover .spindle.toml, docs/spindle/**
// (specs, task/gate/closed/parity files), and .spindle/** (drafts, reports,
// notes, claims, records, local config). Optional customGlobs are checked
// against the cleaned path via internal/glob.Match.
func IsExcludedPath(p string, customGlobs ...string) bool {
	return isExcludedPathWithRoot("", p, customGlobs)
}

func isExcludedPathWithRoot(repoRoot, p string, customGlobs []string) bool {
	clean := NormalizePath(repoRoot, p)
	if clean == "" || clean == "." {
		return false
	}
	if isSpindleOwnedPath(clean) {
		return true
	}
	if !isRepoRelativePath(clean) {
		return false
	}
	for _, g := range customGlobs {
		if g != "" && glob.Match(g, clean) {
			return true
		}
	}
	return false
}

func isRepoRelativePath(clean string) bool {
	if clean == "" || clean == "." || clean == ".." {
		return false
	}
	if strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
		return false
	}
	// Reject Windows drive-prefixed paths (e.g. "C:/...") even when running on POSIX.
	if len(clean) >= 2 && clean[1] == ':' && ((clean[0] >= 'a' && clean[0] <= 'z') || (clean[0] >= 'A' && clean[0] <= 'Z')) {
		return false
	}
	return true
}

// IsProductEdit reports whether editing p targets repository product code
// rather than orchestrator-owned planning/control files under docs/spindle/**
// or .spindle/**. Empty or "." paths return false.
func IsProductEdit(p string) bool {
	return isProductEditWithRoot("", p)
}

func isProductEditWithRoot(repoRoot, p string) bool {
	clean := NormalizePath(repoRoot, p)
	if clean == "" || clean == "." {
		return false
	}
	return !isSpindleOwnedPath(clean)
}

// EstimateTokens returns a deterministic, monotonic token estimate from UTF-8
// content and/or a byte-length hint using ceil(bytes / 4). When both text and
// byteLen are supplied, the larger byte count is used so truncated previews
// with full byte counts are not undercounted. Empty/non-positive inputs return 0.
func EstimateTokens(text string, byteLen int) int {
	n := len(text)
	if byteLen > n {
		n = byteLen
	}
	if n <= 0 {
		return 0
	}
	q := n / 4
	if n%4 != 0 {
		q++
	}
	return q
}

// ShouldCountRead reports whether obs counts toward the orchestrator's
// per-user-message read token budget.
func ShouldCountRead(obs Observation, customGlobs ...string) bool {
	return shouldCountReadWithRoot("", obs, customGlobs)
}

func shouldCountReadWithRoot(repoRoot string, obs Observation, customGlobs []string) bool {
	if obs.IsSubagentResult {
		return false
	}
	switch obs.Kind {
	case ObsRead:
		return !isExcludedPathWithRoot(repoRoot, obs.Path, customGlobs)
	case ObsCommand:
		return !IsSpindleCommand(obs.Command)
	case ObsWeb:
		return true
	case ObsEdit, ObsDelegate, ObsUserMessage:
		return false
	}
	return false
}

type shellToken struct {
	text           string
	quotedBeforeEq bool
}

// IsSpindleCommand reports whether cmd is a single simple invocation of the
// spindle CLI (for example `spindle status`, `spindle task add ...`, or
// `spindle gate run ...`).
//
// Compound operators (&&, ||, ;, |, &, newlines), subshells, command/process
// substitutions ($(...), `...`, <(...), >(...)), input/output redirections
// (other than stderr redirections 2>&1 and 2>/dev/null), and malformed quotes
// all fail closed and return false so compound commands such as
// `spindle status && cat big.go` cannot bypass read token counting.
func IsSpindleCommand(cmd string) bool {
	tokens, ok := tokenizeSimpleCommand(cmd)
	if !ok || len(tokens) == 0 {
		return false
	}
	i := 0
	for i < len(tokens) && isEnvAssignment(tokens[i]) {
		i++
	}
	if i < len(tokens) && isEnvBinary(tokens[i].text) {
		i++
		for i < len(tokens) && isEnvAssignment(tokens[i]) {
			i++
		}
	}
	if i >= len(tokens) {
		return false
	}
	return isSpindleBinary(tokens[i].text)
}

func tokenizeSimpleCommand(s string) ([]shellToken, bool) {
	var tokens []shellToken
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false
	hasQuote := false
	seenEq := false
	quotedBeforeEq := false

	flush := func() {
		if inToken {
			tokens = append(tokens, shellToken{
				text:           cur.String(),
				quotedBeforeEq: quotedBeforeEq,
			})
			cur.Reset()
			inToken = false
			hasQuote = false
			seenEq = false
			quotedBeforeEq = false
		}
	}

	for i := 0; i < len(s); i++ {
		c := s[i]

		if inSingle {
			if c == '\'' {
				inSingle = false
				continue
			}
			if c == '\n' || c == '\r' {
				return nil, false
			}
			cur.WriteByte(c)
			continue
		}

		if inDouble {
			switch c {
			case '"':
				inDouble = false
			case '\\':
				if i+1 >= len(s) {
					return nil, false
				}
				next := s[i+1]
				if next == '\n' || next == '\r' {
					return nil, false
				}
				cur.WriteByte(next)
				i++
			case '`':
				// Command substitution inside double quotes.
				return nil, false
			case '$':
				if i+1 < len(s) && s[i+1] == '(' {
					// Command/arithmetic substitution inside double quotes.
					return nil, false
				}
				cur.WriteByte(c)
			case '\n', '\r':
				return nil, false
			default:
				cur.WriteByte(c)
			}
			continue
		}

		// Outside quotes.
		switch c {
		case ' ', '\t':
			flush()
		case '\n', '\r':
			return nil, false
		case '#':
			if !inToken {
				// Shell comment to end of line; reject if another line follows.
				if strings.ContainsAny(s[i+1:], "\n\r") {
					return nil, false
				}
				return tokens, true
			}
			cur.WriteByte(c)
		case ';', '|', '&', '(', ')', '<', '`':
			return nil, false
		case '>':
			// Allow benign stderr redirections (2>&1, 2>/dev/null) only when
			// immediately preceded by an unquoted token "2".
			if inToken && !hasQuote && cur.String() == "2" {
				if consumed, ok := consumeBenignStderrRedirect(s[i:]); ok {
					cur.Reset()
					inToken = false
					hasQuote = false
					seenEq = false
					quotedBeforeEq = false
					i += consumed - 1
					continue
				}
			}
			return nil, false
		case '$':
			if i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '\'' || s[i+1] == '"') {
				return nil, false
			}
			inToken = true
			cur.WriteByte(c)
		case '{', '}':
			if !inToken && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t') {
				return nil, false
			}
			inToken = true
			cur.WriteByte(c)
		case '\'':
			inToken = true
			inSingle = true
			hasQuote = true
			if !seenEq {
				quotedBeforeEq = true
			}
		case '"':
			inToken = true
			inDouble = true
			hasQuote = true
			if !seenEq {
				quotedBeforeEq = true
			}
		case '\\':
			if i+1 >= len(s) {
				return nil, false
			}
			next := s[i+1]
			if next == '\n' || next == '\r' {
				return nil, false
			}
			inToken = true
			hasQuote = true
			if !seenEq {
				quotedBeforeEq = true
			}
			cur.WriteByte(next)
			i++
		default:
			if c == '=' && !seenEq {
				seenEq = true
			}
			inToken = true
			cur.WriteByte(c)
		}
	}

	if inSingle || inDouble {
		return nil, false
	}
	flush()
	return tokens, true
}

func consumeBenignStderrRedirect(rest string) (int, bool) {
	for _, prefix := range []string{">&1", ">/dev/null"} {
		if strings.HasPrefix(rest, prefix) {
			end := len(prefix)
			if end == len(rest) || rest[end] == ' ' || rest[end] == '\t' {
				return end, true
			}
		}
	}
	return 0, false
}

func isEnvAssignment(tok shellToken) bool {
	if tok.quotedBeforeEq {
		return false
	}
	name, _, ok := strings.Cut(tok.text, "=")
	if !ok || name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func isEnvBinary(prog string) bool {
	if prog == "" {
		return false
	}
	norm := strings.ReplaceAll(prog, "\\", "/")
	if strings.HasSuffix(norm, "/") {
		return false
	}
	base := path.Base(norm)
	return base == "env" || base == "env.exe"
}

func isSpindleBinary(prog string) bool {
	if prog == "" {
		return false
	}
	norm := strings.ReplaceAll(prog, "\\", "/")
	if strings.HasSuffix(norm, "/") {
		return false
	}
	base := path.Base(norm)
	return base == "spindle" || base == "spindle.exe"
}
