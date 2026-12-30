// Package tomlpos maps TOML decode errors and keys to line numbers, and splits
// TOML front matter from a markdown file. Callers keep their own error texts.
package tomlpos

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Delimiter opens and closes front matter.
const Delimiter = "+++"

// typeErrPattern matches a decoder type error, which is not a toml.ParseError:
// "toml: line N (last key \"k\"): msg". The key part may be missing.
var typeErrPattern = regexp.MustCompile(`^toml: line (\d+)(?: \(last key "([^"]*)"\))?: (.*)$`)

// lastKeyPattern finds the key of a decoder error that carries no line.
var lastKeyPattern = regexp.MustCompile(`last key "([^"]+)"`)

// Pos is a decode error's location. Line is 1-based and relative to the
// decoded text. Typed is true for a type error, which names Key (possibly
// empty); a syntax error has no key. Msg is the decoder's message without the
// "toml: line N" prefix.
type Pos struct {
	Line  int
	Key   string
	Msg   string
	Typed bool
}

// Locate extracts the decoder line from a decode error. ok is false when the
// error carries no line.
func Locate(err error) (p Pos, ok bool) {
	var pe toml.ParseError
	if errors.As(err, &pe) && pe.Position.Line > 0 {
		return Pos{Line: pe.Position.Line, Msg: pe.Message}, true
	}
	if m := typeErrPattern.FindStringSubmatch(err.Error()); m != nil {
		n, _ := strconv.Atoi(m[1])
		return Pos{Line: n, Key: m[2], Msg: m[3], Typed: true}, true
	}
	return Pos{}, false
}

// LastKey returns the decoder's "last key" named in err, if any.
func LastKey(err error) (string, bool) {
	if m := lastKeyPattern.FindStringSubmatch(err.Error()); m != nil {
		return m[1], true
	}
	return "", false
}

// KeyLine returns the 1-based index in lines of the first line that assigns
// key ("key =", the key may be quoted) or opens a table named key ("[key]" or
// "[[key]]"), or 0 when none does.
func KeyLine(lines []string, key string) int {
	for i, l := range lines {
		if assigns(strings.TrimLeft(l, " \t"), key) {
			return i + 1
		}
	}
	return 0
}

func assigns(t, key string) bool {
	header := strings.HasPrefix(t, "[")
	if header {
		t = strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(t, "["), "["), " \t")
	}
	t = strings.TrimPrefix(t, `"`)
	t, ok := strings.CutPrefix(t, key)
	if !ok {
		return false
	}
	t = strings.TrimLeft(strings.TrimPrefix(t, `"`), " \t")
	if header {
		return strings.HasPrefix(t, "]")
	}
	return strings.HasPrefix(t, "=")
}

// SplitFrontMatter finds the "+++" front matter at the top of lines. It
// returns the index of the closing delimiter line; the front matter is
// lines[1:end]. Delimiter lines may carry surrounding whitespace. err is
// ErrMissing when line 0 is not a delimiter and ErrUnterminated when no
// closing delimiter follows.
func SplitFrontMatter(lines []string) (end int, err error) {
	if strings.TrimSpace(lines[0]) != Delimiter {
		return -1, ErrMissing
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == Delimiter {
			return i, nil
		}
	}
	return -1, ErrUnterminated
}

// Front matter split errors.
var (
	ErrMissing      = errors.New("missing front matter")
	ErrUnterminated = errors.New("unterminated front matter")
)
