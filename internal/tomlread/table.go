package tomlread

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/stanlrt/spindle/internal/tomlpos"
)

// Table is one TOML table, whose keys are read one by one. A decoder that
// fills a struct does so in random order, stops at the first value of a wrong
// type and ignores the case of keys. So it would give different values for
// the same bytes.
type Table struct {
	*File
	md *toml.MetaData
	// Entry names the table, such as "accept[2]". It is "" for the file.
	Entry  string
	values map[string]toml.Primitive
}

// Open reads the content of the file. It reports false when the syntax is wrong.
func (f *File) Open(data []byte) (Table, bool) {
	var values map[string]toml.Primitive
	md, err := toml.Decode(string(data), &values)
	if err != nil {
		pos, ok := tomlpos.Locate(err)
		if !ok {
			pos.Msg = err.Error()
		}
		f.RefuseAt(pos.Line, "syntax", pos.Msg, "write valid TOML")
		return Table{}, false
	}
	return Table{File: f, md: &md, values: values}, true
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Key is the full name of a key of this table.
func (t Table) Key(name string) string {
	if !bareKey.MatchString(name) {
		name = strconv.Quote(name)
	}
	if t.Entry == "" {
		return name
	}
	return t.Entry + "." + name
}

// Has reports whether the table has the key, also with an empty value.
func (t Table) Has(name string) bool {
	_, ok := t.values[name]
	return ok
}

// position returns the line of a key, or 0. The decoder keeps one position for
// all entries of an array, so only a key of the file itself has a line.
func (t Table) position(name string) int {
	var at toml.ParseError
	if t.Entry == "" && errors.As(t.md.PrimitiveDecode(t.values[name], &locator{}), &at) {
		return at.Position.Line
	}
	return 0
}

// locator refuses every value, because the decoder tells the position of a
// value only in an error.
type locator struct{}

func (*locator) UnmarshalTOML(any) error { return errors.New("located") }

// Only refuses every key that is not known. A later key is refused elsewhere,
// so this does not suggest it.
func (t Table) Only(known []string, later ...string) {
	for _, name := range slices.Sorted(maps.Keys(t.values)) {
		if !slices.Contains(known, name) && !slices.Contains(later, name) {
			t.RefuseAt(t.position(name), t.Key(name), "is not a known key", "remove it, or use one of "+strings.Join(known, ", "))
		}
	}
}

// decode reads the value of a key into v. It reports false when the key is
// missing, or refused because the value is not of the wanted type.
func (t Table) decode(name string, v any, want, fix string) bool {
	value, ok := t.values[name]
	if !ok {
		return false
	}
	if t.md.PrimitiveDecode(value, v) != nil {
		t.Mistyped = true
		t.RefuseAt(t.position(name), t.Key(name), "is not "+want, fix)
		return false
	}
	return true
}

// Text reads a string, which may hold tabs and newlines. Other control
// characters are refused: git takes no NUL in a commit message, and a terminal
// obeys an escape character.
func (t Table) Text(name string) string {
	v := t.str(name)
	t.plain(name, v)
	return v
}

// Line reads a string that must be one line.
func (t Table) Line(name string) string {
	v := t.str(name)
	t.noControl(name, v, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}, "write it as one line of text")
	return v
}

func (t Table) str(name string) (v string) {
	if !t.decode(name, &v, "a string", "write it in quotes") {
		return ""
	}
	return v
}

func (t Table) plain(name, v string) {
	t.noControl(name, strings.ReplaceAll(v, "\r\n", "\n"), func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n'
	}, "remove it")
}

func (t Table) noControl(name, v string, bad func(rune) bool, fix string) {
	if i := strings.IndexFunc(v, bad); i >= 0 {
		r, _ := utf8.DecodeRuneInString(v[i:])
		t.Refuse(t.Key(name), fmt.Sprintf("holds the character %U, which is not allowed here", r), fix)
	}
}

// Texts reads a list of strings, each of them by the rules of Text.
func (t Table) Texts(name string) (v []string) {
	if !t.decode(name, &v, "a list of strings", `write it like ["a", "b"]`) {
		return nil
	}
	for _, s := range v {
		t.plain(name, s)
	}
	return v
}

// Flag reads true or false. A missing key is false.
func (t Table) Flag(name string) (v bool) {
	return t.decode(name, &v, "true or false", "write one of them without quotes") && v
}

// Entries reads an array of tables.
func (t Table) Entries(name string) []Table {
	fix := "write each entry under its own [[" + name + "]] line"
	var list []map[string]toml.Primitive
	if !t.decode(name, &list, "a list of tables", fix) {
		return nil
	}
	var out []Table
	for i, values := range list {
		entry := fmt.Sprintf("%s[%d]", name, i+1)
		if values == nil { // the decoder leaves out what is no table
			t.Mistyped = true
			t.Refuse(entry, "is not a table", fix)
		}
		out = append(out, Table{t.File, t.md, entry, values})
	}
	return out
}

// Duration reads value, which is the text of the key, as a time above zero.
func (t Table) Duration(name, value string) time.Duration {
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		t.Refuse(t.Key(name), fmt.Sprintf("%q is not a time above zero", value), `write it like "60s"`)
		return 0
	}
	return d
}
