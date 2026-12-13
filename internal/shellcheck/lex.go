package shellcheck

import (
	"errors"
	"regexp"
	"strings"
)

// maxDepth bounds the recursion into substitutions and shell strings.
const maxDepth = 8

var errUnbalanced = errors.New("unbalanced quote or substitution")

// heredocWord matches a word that opens a here-doc: "<<WORD", "<<-WORD" or a
// bare "<<" or "<<-" whose delimiter is the next word. Group 1 is the "-"
// flag and group 2 the delimiter, empty for a bare operator. A "<<<" here-
// string does not match: its group 2 starts with "<".
var heredocWord = regexp.MustCompile(`^[0-9]*<<(-?)([^<].*|)$`)

// heredoc is a here-doc whose body starts on the line after the current one.
type heredoc struct {
	delim string
	strip bool // <<- : leading tabs are ignored on the delimiter line
}

// command is one simple command. pipeNext holds the words of the command that
// reads its output through a pipe ("|" or "|&"), nil when it is not piped.
type command struct {
	words    []string
	pipeNext []string
}

// lex splits s into simple commands, each a list of words. Command and
// backtick substitutions are lexed recursively and their commands join the
// result; the substitution itself leaves the placeholder word "$".
func lex(s string, depth int) ([][]string, error) {
	cmds, err := lexCommands(s, depth)
	if err != nil || cmds == nil {
		return nil, err
	}
	out := make([][]string, len(cmds))
	for i, c := range cmds {
		out[i] = c.words
	}
	return out, nil
}

// lexCommands is lex with pipe boundaries: a command that feeds a pipe
// carries the words of its reader in pipeNext.
func lexCommands(s string, depth int) ([]command, error) {
	if depth > maxDepth {
		return nil, nil
	}
	var (
		cmds     []command
		pipeSrc  = -1 // index in cmds of the command whose pipe is open
		cur      []string
		word     strings.Builder
		inWord   bool
		heredocs []heredoc // here-docs opened on this line, bodies still unread
		pending  *heredoc  // a bare << or <<- was read; the next word is its delimiter
		quoteAt  = -1      // byte offset in word where quoting began, -1 if none
		inArith  bool      // inside (( ... )), where << is a shift
		arithEnd int       // offset of the "))" that closes the arithmetic
	)
	markQuote := func() {
		if quoteAt < 0 {
			quoteAt = word.Len()
		}
	}
	endWord := func() {
		if !inWord {
			return
		}
		w := word.String()
		switch {
		case pending != nil:
			pending.delim = w
			heredocs = append(heredocs, *pending)
			pending = nil
		case !inArith:
			// A quoted or escaped << is data, not an operator. The check is
			// on where quoting began, so a quoted delimiter after << still counts.
			m := heredocWord.FindStringSubmatch(w)
			if m != nil && (quoteAt < 0 || quoteAt >= strings.Index(w, "<<")+2) {
				h := heredoc{delim: m[2], strip: m[1] == "-"}
				if h.delim == "" {
					pending = &h
				} else {
					heredocs = append(heredocs, h)
				}
			}
		}
		cur = append(cur, w)
		word.Reset()
		inWord = false
		quoteAt = -1
	}
	endCmd := func() {
		endWord()
		if len(cur) > 0 {
			if pipeSrc >= 0 {
				cmds[pipeSrc].pipeNext = cur
				pipeSrc = -1
			}
			cmds = append(cmds, command{words: cur})
			cur = nil
		}
	}
	// subst lexes the substitution body and records its commands.
	subst := func(body string) error {
		sub, err := lexCommands(body, depth+1)
		if err != nil {
			return err
		}
		cmds = append(cmds, sub...)
		word.WriteByte('$')
		inWord = true
		return nil
	}
	for i := 0; i < len(s); i++ {
		if inArith && i > arithEnd {
			inArith = false
		}
		c := s[i]
		if c == '(' && !inWord && !inArith && i+1 < len(s) && s[i+1] == '(' {
			if k := strings.Index(s[i+2:], "))"); k >= 0 {
				inArith, arithEnd = true, i+2+k
			}
		}
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '|':
			endCmd()
			switch {
			case i+1 < len(s) && s[i+1] == '|': // "||" is a list operator
				i++
			case len(cmds) > 0:
				if i+1 < len(s) && s[i+1] == '&' { // "|&" pipes stderr too
					i++
				}
				pipeSrc = len(cmds) - 1
			}
		case c == '\n' || c == ';' || c == '(' || c == ')':
			endCmd()
			if c == '\n' && len(heredocs) > 0 {
				i = skipHeredocs(s, i, heredocs)
				heredocs = nil
			}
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
					markQuote()
					word.WriteByte(s[i])
					inWord = true
				}
			}
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, errUnbalanced
			}
			markQuote()
			word.WriteString(s[i+1 : i+1+end])
			inWord = true
			i += end + 1
		case c == '"':
			markQuote()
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
				} else if d == '`' || (d == '$' && j+1 < len(s) && s[j+1] == '(') {
					end, err := substAt(s, j, subst)
					if err != nil {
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
		case c == '`' || (c == '$' && i+1 < len(s) && s[i+1] == '('):
			end, err := substAt(s, i, subst)
			if err != nil {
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

// skipHeredocs returns the index of the byte before the body of the last
// here-doc in docs. Bodies follow the newline at s[nl] in order; each ends at
// its delimiter line, or at the end of s. Body lines are data, not commands,
// so the lexer does not read them.
func skipHeredocs(s string, nl int, docs []heredoc) int {
	pos := nl + 1
	for _, d := range docs {
		for pos < len(s) {
			end := strings.IndexByte(s[pos:], '\n')
			line, next := s[pos:], len(s)
			if end >= 0 {
				line, next = s[pos:pos+end], pos+end+1
			}
			if d.strip {
				line = strings.TrimLeft(line, "\t")
			}
			pos = next
			if line == d.delim {
				break
			}
		}
	}
	return pos - 1
}

// substAt runs subst on the command substitution that opens at s[k], either
// "$(" or a backtick, and returns the index of its closing byte.
func substAt(s string, k int, subst func(string) error) (int, error) {
	if s[k] == '`' {
		end, err := matchBacktick(s, k)
		if err != nil {
			return 0, err
		}
		return end, subst(unescapeBacktick(s[k+1 : end]))
	}
	end, err := matchParen(s, k+1)
	if err != nil {
		return 0, err
	}
	return end, subst(s[k+2 : end])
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
