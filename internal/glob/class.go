package glob

import (
	"path"
	"strings"
	"unicode/utf8"
)

// namedClasses are the names git knows in "[[:name:]]", as members of a class
// in the syntax of path.Match. Like git, they hold ASCII characters only.
var namedClasses = map[string]string{
	"alnum":  "0-9A-Za-z",
	"alpha":  "A-Za-z",
	"blank":  " \t",
	"cntrl":  "\x00-\x1f\x7f",
	"digit":  "0-9",
	"graph":  "!-~",
	"lower":  "a-z",
	"print":  " -~",
	"punct":  "!-/:-@\\[-`{-~",
	"space":  " \t\n\r",
	"upper":  "A-Z",
	"xdigit": "0-9A-Fa-f",
}

// Valid reports whether pattern is well formed. A pattern that is not matches
// nothing except the file or folder of exactly that name. A class cannot hold
// a "/", because "/" always ends a segment.
func Valid(pattern string) bool {
	for _, segment := range split(pattern) {
		translated, ok := translate(segment)
		if !ok {
			return false
		}
		if _, err := path.Match(translated, ""); err != nil {
			return false
		}
	}
	return true
}

// translate writes a segment with git's bracket classes in the syntax of
// path.Match. It returns false when a class has no end or an unknown name.
func translate(segment string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(segment); {
		switch {
		case segment[i] == '\\' && i+1 < len(segment):
			b.WriteString(segment[i : i+2])
			i += 2
		case segment[i] == '[':
			n, ok := class(&b, segment[i:])
			if !ok {
				return "", false
			}
			i += n
		default:
			b.WriteByte(segment[i])
			i++
		}
	}
	return b.String(), true
}

// class translates the class at the start of s and returns its length. It
// reads members as git does: "!" negates like "^", a "]" in first place is a
// member, and so is a "-" that does not stand between the ends of a range.
// Every member gets a backslash, so that path.Match reads it as a character.
func class(b *strings.Builder, s string) (int, bool) {
	i := 1
	b.WriteByte('[')
	if i < len(s) && (s[i] == '!' || s[i] == '^') {
		b.WriteByte('^')
		i++
	}
	// start is the last member, if a range can start there.
	start := ""
	// member writes the character at i, which a backslash may precede.
	member := func() bool {
		if i < len(s) && s[i] == '\\' {
			i++
		}
		if i >= len(s) {
			return false
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		start = `\` + s[i:i+size]
		b.WriteString(start)
		i += size
		return true
	}
	for first := true; first || i >= len(s) || s[i] != ']'; first = false {
		if i >= len(s) {
			return 0, false
		}
		if start != "" && s[i] == '-' && i+1 < len(s) && s[i+1] != ']' {
			// The start is a member by itself too: git selects it even when
			// the range runs backwards and is empty.
			b.WriteString(start + "-")
			i++
			if !member() {
				return 0, false
			}
			start = ""
			continue
		}
		if name, ok := className(s[i:]); ok {
			members, known := namedClasses[name]
			if !known {
				return 0, false
			}
			b.WriteString(members)
			i += len("[::]") + len(name)
			start = ""
			continue
		}
		if !member() {
			return 0, false
		}
	}
	b.WriteByte(']')
	return i + 1, true
}

// className returns the name in a "[:name:]" at the start of s. Without the
// closing ":]", the "[" is an ordinary member.
func className(s string) (string, bool) {
	rest, ok := strings.CutPrefix(s, "[:")
	if !ok {
		return "", false
	}
	inner, _, ok := strings.Cut(rest, "]")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(inner, ":")
}
