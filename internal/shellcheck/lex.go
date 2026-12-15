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

// command is one simple command. pipeTo is the index in the command list of
// the command that reads its output through a pipe ("|" or "|&"), -1 when it
// is not piped.
// group lists the ids of the "{ }" and "( )" groups that enclose the command,
// innermost last. A command lexed from a process substitution carries its
// opener in procSub ("<" or ">") and the index of the command the
// substitution belongs to in outer, -1 when unknown. nested marks a command
// that came from a substitution body, as seen by the lexer that read it.
// spans holds, for each word, its start and end byte offsets in the string
// the lexer read, quotes included; a nested command's offsets are in its
// substitution body.
type command struct {
	words   []string
	spans   [][2]int
	pipeTo  int
	group   []int
	procSub byte
	outer   int
	nested  bool
}

// scope is an open construct. kind is '{' for a "{ ... }" list, '(' for a
// "( ... )" subshell (both are groups, with an id), 'c' for a "case ... esac"
// whose ")" ends a pattern, and 'p' for a "(" that is not a group, such as
// an array "a=(1 2)" or a function "f()".
type scope struct {
	id   int
	kind byte
}

// controlWords may precede a group opener or closer in a command.
var controlWords = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true, "!": true, "time": true}

// groupWord returns the first word of a command past control keywords: "{"
// and "}" there open and close a group.
func groupWord(words []string) string {
	for _, w := range words {
		if !controlWords[w] {
			return w
		}
	}
	return ""
}

// startsCommand reports whether only control keywords precede, so that a "("
// here opens a group, as in "! ( a )".
func startsCommand(words []string) bool {
	for _, w := range words {
		if !controlWords[w] {
			return false
		}
	}
	return true
}

func hasGroup(ids []int, id int) bool {
	for _, g := range ids {
		if g == id {
			return true
		}
	}
	return false
}

// isProcSub reports whether the word w ends in a process substitution operator.
func isProcSub(w string) bool {
	_, ok := procOpSplit(w)
	return ok
}

// procOpSplit reports whether the word w, which a "(" follows, ends in a
// "<" or ">" that opens a process substitution. It returns the word before
// the operator, "" when the word is only the operator and its file descriptor.
// A "<<(", ">>(", ">&(" or "&>(" is not one.
func procOpSplit(w string) (before string, ok bool) {
	if w == "" || (w[len(w)-1] != '<' && w[len(w)-1] != '>') {
		return "", false
	}
	before = w[:len(w)-1]
	if strings.TrimLeft(before, "0123456789") == "" {
		return "", true
	}
	if strings.ContainsAny(before[len(before)-1:], "<>&") {
		return "", false
	}
	return before, true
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
// carries its reader in pipeTo, and a pipe after a group feeds
// every command of the group.
func lexCommands(s string, depth int) ([]command, error) {
	return lexBody(s, depth, new(int))
}

// lexBody is lexCommands with the group id counter shared by the nested
// substitutions, so ids are unique across one parse.
func lexBody(s string, depth int, gid *int) ([]command, error) {
	if depth > maxDepth {
		return nil, nil
	}
	var (
		cmds     []command
		pipeSrcs []int // indices in cmds of the commands whose pipe is open
		procWait []int // indices of process substitution commands waiting for their outer command
		stack    []scope
		closed   = -1 // id of the group just closed, -1 when the last command did not close one
		cur      []string
		curSpans [][2]int
		word     strings.Builder
		inWord   bool
		wordAt   = -1      // offset in s where the current word starts, -1 if none
		wordEnd  int       // offset in s just past the current word's last byte
		byteAt   int       // offset of the byte the loop reads, when no word is open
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
		curSpans = append(curSpans, [2]int{wordAt, wordEnd})
		word.Reset()
		inWord = false
		quoteAt = -1
		wordAt = -1
	}
	endCmd := func() {
		endWord()
		if len(cur) == 0 {
			return
		}
		idx := len(cmds)
		if skipPrefix(cur, 0) < len(cur) {
			// Redirections after a group close, as in "( a ) 2>&1 | b", keep
			// the group as the pipe source.
			closed = -1
		}
		w := groupWord(cur)
		for _, x := range cur {
			// Each leading "{" opens a group, as in "{ { a; }; }".
			if controlWords[x] {
				continue
			}
			if x != "{" {
				break
			}
			*gid++
			stack = append(stack, scope{id: *gid, kind: '{'})
		}
		if w == "case" {
			stack = append(stack, scope{kind: 'c'})
		}
		c := command{words: cur, spans: curSpans, pipeTo: -1, outer: -1}
		for _, sc := range stack {
			if sc.kind == '{' || sc.kind == '(' {
				c.group = append(c.group, sc.id)
			}
		}
		if top := len(stack) - 1; top >= 0 {
			switch {
			case w == "}" && stack[top].kind == '{':
				closed = stack[top].id
				stack = stack[:top]
			case w == "esac" && stack[top].kind == 'c':
				stack = stack[:top]
			}
		}
		for _, j := range pipeSrcs {
			cmds[j].pipeTo = idx
		}
		pipeSrcs = nil
		for _, j := range procWait {
			cmds[j].outer = idx
		}
		procWait = nil
		cmds = append(cmds, c)
		cur = nil
		curSpans = nil
	}
	// subst lexes the substitution body and records its commands, shifting
	// their command indices to their place in cmds.
	// A non-zero kind marks the commands at the body's top level as process
	// substitution commands; commands from nested substitutions are not.
	substKind := func(body string, kind byte) error {
		sub, err := lexBody(body, depth+1, gid)
		if err != nil {
			return err
		}
		off := len(cmds)
		for i := range sub {
			if kind != 0 && !sub[i].nested && sub[i].procSub == 0 {
				sub[i].procSub = kind
				procWait = append(procWait, off+i)
			}
			sub[i].nested = true
			if sub[i].pipeTo >= 0 {
				sub[i].pipeTo += off
			}
			if sub[i].procSub != 0 && sub[i].outer >= 0 {
				sub[i].outer += off
			}
		}
		cmds = append(cmds, sub...)
		word.WriteByte('$')
		inWord = true
		return nil
	}
	subst := func(body string) error { return substKind(body, 0) }
	for i := 0; i < len(s); i++ {
		if inArith && i > arithEnd+1 {
			inArith = false
		}
		if !inWord {
			byteAt = i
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
				pipeSrcs = nil
				if closed >= 0 {
					// A pipe after a group reads the output of the whole group.
					for j := range cmds {
						if hasGroup(cmds[j].group, closed) && cmds[j].pipeTo < 0 {
							pipeSrcs = append(pipeSrcs, j)
						}
					}
				} else {
					pipeSrcs = []int{len(cmds) - 1}
				}
			}
			closed = -1
		case c == '(' && inWord && quoteAt < 0 && isProcSub(word.String()):
			// "<(" and ">(" are process substitutions: the body is lexed like
			// "$(", and the word goes on. The operator is a word of its own,
			// as in "head<(x)".
			end, err := matchParen(s, i)
			if err != nil {
				return nil, err
			}
			w := word.String()
			kind := w[len(w)-1]
			if before, _ := procOpSplit(w); before != "" {
				// The operator is unquoted, so its bytes end the raw word.
				wordEnd = i - (len(w) - len(before))
				word.Reset()
				word.WriteString(before)
				endWord()
				wordAt = wordEnd
				word.WriteString(w[len(before):])
				inWord = true
			}
			if err := substKind(s[i+1:end], kind); err != nil {
				return nil, err
			}
			i = end
		case c == '\n' || c == ';' || c == '(' || c == ')':
			atStart := !inWord && startsCommand(cur)
			endCmd()
			if c == '\n' || c == ';' {
				// A separator ends the list, so a group closed before it no
				// longer feeds a pipe that follows.
				closed = -1
			}
			switch {
			case c == '(' && atStart && !inArith:
				*gid++
				stack = append(stack, scope{id: *gid, kind: '('})
			case c == '(' && !inArith:
				// An array "a=(1 2)" or a function "f()": no group.
				stack = append(stack, scope{kind: 'p'})
			case c == ')' && !inArith && len(stack) > 0:
				// A case pattern's ")" closes nothing.
				switch top := stack[len(stack)-1]; top.kind {
				case '(':
					closed = top.id
					stack = stack[:len(stack)-1]
				case 'p':
					stack = stack[:len(stack)-1]
				}
			}
			if c == '\n' && len(heredocs) > 0 {
				i = skipHeredocs(s, i, heredocs)
				heredocs = nil
			}
		case c == '&':
			if inWord && (strings.HasSuffix(word.String(), ">") || strings.HasSuffix(word.String(), "<")) {
				word.WriteByte(c)
			} else {
				endCmd()
				closed = -1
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
		if inWord {
			if wordAt < 0 {
				wordAt = byteAt
			}
			wordEnd = i + 1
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
