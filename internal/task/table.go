package task

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/stanlrt/spindle/internal/tomlpos"
)

// table is one TOML table, whose keys are read one by one. A decoder that
// fills a struct does so in random order, stops at the first value of a wrong
// type and ignores the case of keys. So it would give different values for
// the same bytes.
type table struct {
	*checker
	md *toml.MetaData
	// entry names the table, such as "accept[2]". It is "" for the file.
	entry  string
	values map[string]toml.Primitive
}

// open reads a TOML file. It reports false when the syntax is wrong.
func (c *checker) open(data []byte) (table, bool) {
	var values map[string]toml.Primitive
	md, err := toml.Decode(string(data), &values)
	if err != nil {
		pos, ok := tomlpos.Locate(err)
		if !ok {
			pos.Msg = err.Error()
		}
		c.refuseAt(pos.Line, "syntax", pos.Msg, "write valid TOML")
		return table{}, false
	}
	return table{checker: c, md: &md, values: values}, true
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// key is the full name of a key of this table.
func (t table) key(name string) string {
	if !bareKey.MatchString(name) {
		name = strconv.Quote(name)
	}
	if t.entry == "" {
		return name
	}
	return t.entry + "." + name
}

func (t table) has(name string) bool {
	_, ok := t.values[name]
	return ok
}

// position returns the line of a key, or 0. The decoder keeps one position for
// all entries of an array, so only a key of the file itself has a line.
func (t table) position(name string) int {
	var at toml.ParseError
	if t.entry == "" && errors.As(t.md.PrimitiveDecode(t.values[name], &locator{}), &at) {
		return at.Position.Line
	}
	return 0
}

// locator refuses every value, because the decoder tells the position of a
// value only in an error.
type locator struct{}

func (*locator) UnmarshalTOML(any) error { return errors.New("located") }

// only refuses every key that is not known. A later key is refused elsewhere,
// so this does not suggest it.
func (t table) only(known []string, later ...string) {
	for _, name := range slices.Sorted(maps.Keys(t.values)) {
		if !slices.Contains(known, name) && !slices.Contains(later, name) {
			t.refuseAt(t.position(name), t.key(name), "is not a known key", "remove it, or use one of "+strings.Join(known, ", "))
		}
	}
}

// decode reads the value of a key into v. It reports false when the key is
// missing, or refused because the value is not of the wanted type.
func (t table) decode(name string, v any, want, fix string) bool {
	value, ok := t.values[name]
	if !ok {
		return false
	}
	if t.md.PrimitiveDecode(value, v) != nil {
		t.mistyped = true
		t.refuseAt(t.position(name), t.key(name), "is not "+want, fix)
		return false
	}
	return true
}

// text reads a string, which may hold tabs and newlines. Other control
// characters are refused: git takes no NUL in a commit message, and a terminal
// obeys an escape character.
func (t table) text(name string) string {
	v := t.str(name)
	t.plain(name, v)
	return v
}

// line reads a string that must be one line.
func (t table) line(name string) string {
	v := t.str(name)
	t.noControl(name, v, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}, "write it as one line of text")
	return v
}

func (t table) str(name string) (v string) {
	if !t.decode(name, &v, "a string", "write it in quotes") {
		return ""
	}
	return v
}

func (t table) plain(name, v string) {
	t.noControl(name, strings.ReplaceAll(v, "\r\n", "\n"), func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n'
	}, "remove it")
}

func (t table) noControl(name, v string, bad func(rune) bool, fix string) {
	if i := strings.IndexFunc(v, bad); i >= 0 {
		r, _ := utf8.DecodeRuneInString(v[i:])
		t.refuse(t.key(name), fmt.Sprintf("holds the character %U, which is not allowed here", r), fix)
	}
}

func (t table) texts(name string) (v []string) {
	if !t.decode(name, &v, "a list of strings", `write it like ["a", "b"]`) {
		return nil
	}
	for _, s := range v {
		t.plain(name, s)
	}
	return v
}

func (t table) flag(name string) (v bool) {
	return t.decode(name, &v, "true or false", "write one of them without quotes") && v
}

// entries reads an array of tables.
func (t table) entries(name string) []table {
	fix := "write each entry under its own [[" + name + "]] line"
	var list []map[string]toml.Primitive
	if !t.decode(name, &list, "a list of tables", fix) {
		return nil
	}
	var out []table
	for i, values := range list {
		entry := fmt.Sprintf("%s[%d]", name, i+1)
		if values == nil { // the decoder leaves out what is no table
			t.mistyped = true
			t.refuse(entry, "is not a table", fix)
		}
		out = append(out, table{t.checker, t.md, entry, values})
	}
	return out
}
