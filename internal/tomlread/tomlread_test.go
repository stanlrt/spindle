package tomlread

import (
	"slices"
	"testing"
	"time"
)

// open reads data, which must have a valid syntax.
func open(t *testing.T, data string) (*File, Table) {
	t.Helper()
	f := &File{Name: "f.toml"}
	top, ok := f.Open([]byte(data))
	if !ok {
		t.Fatal(f.Problems)
	}
	return f, top
}

func wantTexts(t *testing.T, got []Problem, want ...string) {
	t.Helper()
	var texts []string
	for _, p := range got {
		texts = append(texts, p.Error())
	}
	if !slices.Equal(texts, want) {
		t.Errorf("problems = %q\nwant       %q", texts, want)
	}
}

func TestGlob(t *testing.T) {
	const start = "f.toml: inputs: "
	for g, want := range map[string]string{
		"src/**": "", "**": "", "src": "", "src/": "", "app/[id]/x": "", `a\{b,c}`: "", `\!a`: "",
		"":        start + `an empty glob matches the whole repository; write "**" if you mean that, or remove it`,
		" a":      start + `glob " a" starts or ends with a blank; write "a"`,
		"!a":      start + `glob "!a" cannot leave files out; list only what counts, or write "\\!a" if the name starts with that character`,
		":a":      start + `glob ":a" is a pathspec of git; write only the path, or write "\\:a" if the name starts with that character`,
		"/a":      start + `glob "/a" leaves the repository; write a path relative to the root of the repository`,
		"a/../..": start + `glob "a/../.." leaves the repository; write a path relative to the root of the repository`,
		"./":      start + `glob "./" matches nothing in this form; write "**"`,
		"a//b":    start + `glob "a//b" matches nothing in this form; write "a/b"`,
		"a/{b,c}": start + `glob "a/{b,c}" lists alternatives in braces, which match nothing; write one glob for each, or "\\{" for the character itself`,
		"a/**/":   start + `glob "a/**/" matches nothing in this form; write "a/**"`,
		"a*/":     start + `glob "a*/" matches nothing in this form; write "a*/**"`,
		"a[b":     start + `glob "a[b" is malformed; close each "[" before the next "/", with a character or a known name such as [:alpha:] in it, or write "\\[" for the character itself`,
	} {
		f := &File{Name: "f.toml"}
		f.Glob("inputs", g, "what counts")
		if want == "" {
			wantTexts(t, f.Problems)
		} else {
			wantTexts(t, f.Problems, want)
		}
	}
}

func TestDuration(t *testing.T) {
	for value, want := range map[string]time.Duration{"90s": 90 * time.Second, "1h30m": 90 * time.Minute, "0s": 0, "-1s": 0, "60": 0, "": 0} {
		f, top := open(t, "")
		if got := top.Duration("budget", value); got != want || (len(f.Problems) == 0) != (want > 0) {
			t.Errorf("Duration(%q) = %s with %q, want %s", value, got, f.Problems, want)
		}
	}
	f, top := open(t, "")
	top.Duration("budget", "soon")
	wantTexts(t, f.Problems, `f.toml: budget: "soon" is not a time above zero; write it like "60s"`)
}

func TestEntries(t *testing.T) {
	f, top := open(t, "[[rule]]\nname = \"a\"\n[[rule]]\nname = \"b\"\nother = 1\n")
	var got []string
	for _, e := range top.Entries("rule") {
		e.Only([]string{"name"})
		got = append(got, e.Entry+"="+e.Text("name"))
	}
	if !slices.Equal(got, []string{"rule[1]=a", "rule[2]=b"}) || f.Mistyped {
		t.Errorf("entries = %q, Mistyped = %t", got, f.Mistyped)
	}
	wantTexts(t, f.Problems, "f.toml: rule[2].other: is not a known key; remove it, or use one of name")
	if got := top.Entries("missing"); len(got) != 0 || len(f.Problems) != 1 {
		t.Errorf("a missing key gives %d entries and the problems %q", len(got), f.Problems)
	}
}

// Every reader marks the file, so that its caller leaves out the rules about
// values.
func TestMistyped(t *testing.T) {
	const fix = "write each entry under its own [[x]] line"
	for _, tc := range []struct {
		name, data string
		read       func(Table)
		want       []string
	}{
		{"text", "x = 1", func(top Table) { top.Text("x") }, []string{"f.toml:1: x: is not a string; write it in quotes"}},
		{"line", "\nx = []", func(top Table) { top.Line("x") }, []string{"f.toml:2: x: is not a string; write it in quotes"}},
		{"texts", `x = "a"`, func(top Table) { top.Texts("x") }, []string{`f.toml:1: x: is not a list of strings; write it like ["a", "b"]`}},
		{"flag", `x = "true"`, func(top Table) { top.Flag("x") }, []string{"f.toml:1: x: is not true or false; write one of them without quotes"}},
		{"entries", `x = "a"`, func(top Table) { top.Entries("x") }, []string{"f.toml:1: x: is not a list of tables; " + fix}},
		{"entry", "x = [1]", func(top Table) { top.Entries("x") }, []string{"f.toml: x[1]: is not a table; " + fix}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, top := open(t, tc.data)
			tc.read(top)
			if !f.Mistyped {
				t.Error("the file is not marked")
			}
			wantTexts(t, f.Problems, tc.want...)
		})
	}
	f, top := open(t, `x = "a"`)
	if top.Text("x") != "a" || top.Text("y") != "" || f.Mistyped {
		t.Errorf("a value of the right type and a missing one mark the file: %q", f.Problems)
	}
}
