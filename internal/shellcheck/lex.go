package shellcheck

import (
	"errors"
	"strings"
)

// maxDepth bounds the recursion into substitutions and shell strings.
const maxDepth = 8

var errUnbalanced = errors.New("unbalanced quote or substitution")

// lex splits s into simple commands, each a list of words. Command and
// backtick substitutions are lexed recursively and their commands join the
// result; the substitution itself leaves the placeholder word "$".
func lex(s string, depth int) ([][]string, error) {
	if depth > maxDepth {
		return nil, nil
	}
	var (
		cmds   [][]string
		cur    []string
		word   strings.Builder
		inWord bool
	)
	endWord := func() {
		if inWord {
			cur = append(cur, word.String())
			word.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		endWord()
		if len(cur) > 0 {
			cmds = append(cmds, cur)
			cur = nil
		}
	}
	// subst lexes the substitution body and records its commands.
	subst := func(body string) error {
		sub, err := lex(body, depth+1)
		if err != nil {
			return err
		}
		cmds = append(cmds, sub...)
		word.WriteByte('$')
		inWord = true
		return nil
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '\n' || c == ';' || c == '|' || c == '(' || c == ')':
			endCmd()
		case c == '&':
			if inWord && (strings.HasSuffix(word.String(), ">") || strings.HasSuffix(word.String(), "<")) {
				word.WriteByte(c)
			} else {
				endCmd()
			}
		case c == '#' && !inWord:
			for i < len(s) && s[i] != '\n' {
				i++
			}
			i--
		case c == '\\':
			if i+1 < len(s) {
				i++
				if s[i] != '\n' {
					word.WriteByte(s[i])
					inWord = true
				}
			}
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, errUnbalanced
			}
			word.WriteString(s[i+1 : i+1+end])
			inWord = true
			i += end + 1
		case c == '"':
			j := i + 1
			closed := false
			for ; j < len(s); j++ {
				d := s[j]
				if d == '\\' && j+1 < len(s) {
					word.WriteByte(s[j+1])
					j++
				} else if d == '"' {
					closed = true
					break
				} else if d == '$' && j+1 < len(s) && s[j+1] == '(' {
					end, err := matchParen(s, j+1)
					if err != nil {
						return nil, err
					}
					if err := subst(s[j+2 : end]); err != nil {
						return nil, err
					}
					j = end
				} else if d == '`' {
					end, err := matchBacktick(s, j)
					if err != nil {
						return nil, err
					}
					if err := subst(unescapeBacktick(s[j+1 : end])); err != nil {
						return nil, err
					}
					j = end
				} else {
					word.WriteByte(d)
				}
			}
			if !closed {
				return nil, errUnbalanced
			}
			inWord = true
			i = j
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			end, err := matchParen(s, i+1)
			if err != nil {
				return nil, err
			}
			if err := subst(s[i+2 : end]); err != nil {
				return nil, err
			}
			i = end
		case c == '`':
			end, err := matchBacktick(s, i)
			if err != nil {
				return nil, err
			}
			if err := subst(unescapeBacktick(s[i+1 : end])); err != nil {
				return nil, err
			}
			i = end
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	endCmd()
	return cmds, nil
}

// matchParen returns the index of the ")" that closes the "(" at s[open].
func matchParen(s string, open int) (int, error) {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return 0, errUnbalanced
			}
			i += end + 1
		case '"':
			j := i + 1
			for ; j < len(s) && s[j] != '"'; j++ {
				if s[j] == '\\' {
					j++
				}
			}
			if j >= len(s) {
				return 0, errUnbalanced
			}
			i = j
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return 0, errUnbalanced
}

// matchBacktick returns the index of the backtick that closes the one at
// s[open].
func matchBacktick(s string, open int) (int, error) {
	for i := open + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '`':
			return i, nil
		}
	}
	return 0, errUnbalanced
}

func unescapeBacktick(s string) string {
	return strings.NewReplacer("\\`", "`", "\\\\", "\\").Replace(s)
}
