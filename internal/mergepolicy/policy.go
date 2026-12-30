// Package mergepolicy decides whether a finished change merges by itself or
// waits for a person, by the types of the change. It is pure: it gets the
// decoded settings, lists of paths and the answers of the reviewer, and never
// reads a repository.
//
// The settings must come from trunk, or a branch could loosen its own policy.
package mergepolicy

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/stanlrt/spindle/internal/glob"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/trunk"
)

// File is the settings file that holds the policy.
const File = trunk.ControlFile

// Gates is the one type that has files without a paths line: the settings file
// and those of the gates on trunk.
const Gates = "gates"

// Mode says whether a change merges by itself.
type Mode string

// The modes. ByType is only for the whole policy, not for one type.
const (
	Ask    Mode = "ask"
	Auto   Mode = "auto"
	ByType Mode = "by-type"
)

// Policy is the merge policy of a repository. The zero value lets nothing
// merge by itself.
type Policy struct {
	Merge Mode
	Types []Type // sorted by name
}

// Type is one type of change.
type Type struct {
	Name string
	// Means is the sentence by which the reviewer recognises the type.
	Means string
	// Paths are globs. They are nil without a paths line, and empty but not nil
	// when the line says that the repository has no such files.
	Paths []string
	Merge Mode // Ask or Auto
	// DualVendor requires two distinct-vendor reviewer passes when a change
	// matches this type.
	DualVendor bool
}

// builtIn returns the types that every repository has. A table in the file
// replaces only the keys that it names.
func builtIn() map[string]Type {
	return map[string]Type{
		"login":      {Name: "login", Means: "Sign-in, sessions, permissions and secrets", Merge: Ask},
		"payments":   {Name: "payments", Means: "Prices, charges, refunds and invoices", Merge: Ask},
		"migrations": {Name: "migrations", Means: "Changes to stored data or its format", Merge: Ask},
		Gates:        {Name: Gates, Means: "Changes to an existing gate, or to what decides whether a change may merge. A new proposed gate is not one", Merge: Ask},
	}
}

// Read reads the keys "merge" and "types" of the settings file, decoded into a
// map. It refuses these two in any other case, such as "Merge", because a
// reader that decodes the file into a struct ignores the case and would take
// them for known. It ignores all other keys, which their own reader must refuse
// if it does not know them. An empty or nil map gives the defaults. With a
// problem the policy is the zero value.
func Read(settings map[string]any) (Policy, []task.Problem) {
	r := &reader{}
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		for _, known := range []string{"merge", "types"} {
			if k != known && strings.EqualFold(k, known) {
				r.refuse(quoteKey(k), "is not a known key", fmt.Sprintf("write %q in lower case", known))
			}
		}
	}
	p := Policy{Merge: ByType}
	if v, ok := settings["merge"]; ok {
		p.Merge = r.mode("merge", v, ByType, Auto, Ask)
	}
	types := builtIn()
	if v, ok := settings["types"]; ok {
		const fix = "write each type under its own [types.<name>] line"
		tables, _ := r.table("types", v, fix)
		for _, name := range slices.Sorted(maps.Keys(tables)) {
			if !namePattern.MatchString(name) {
				r.refuse("types", fmt.Sprintf("%q is not a kebab-case name", name), `rename the type, for example "public-api"`)
			}
			key := "types." + quoteKey(name)
			if values, ok := r.table(key, tables[name], fix); ok {
				// The lower case only matters for a refused name: [types.Login]
				// is not told that it lacks what login has by default.
				t := types[strings.ToLower(name)]
				t.Name = name
				types[name] = r.readType(key, t, values)
			}
		}
	}
	if len(r.problems) > 0 {
		return Policy{}, r.problems
	}
	for _, name := range slices.Sorted(maps.Keys(types)) {
		p.Types = append(p.Types, types[name])
	}
	return p, nil
}

// WithoutPaths names the types that have no paths line, so that only the
// reviewer recognises them. The type gates is never among them, because its
// files are known without the line.
func (p Policy) WithoutPaths() []string {
	var out []string
	for _, t := range p.Types {
		if t.Paths == nil && t.Name != Gates {
			out = append(out, t.Name)
		}
	}
	return out
}

var (
	namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	bareKey     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// quoteKey writes one part of a key as TOML does. A quoted key may hold any
// character, also one that a terminal obeys.
func quoteKey(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return strconv.Quote(k)
}

// reader collects the problems of the file.
type reader struct{ problems []task.Problem }

func (r *reader) refuse(key, rule, fix string) {
	r.problems = append(r.problems, task.Problem{File: File, Key: key, Rule: rule, Fix: fix})
}

func (r *reader) table(key string, v any, fix string) (map[string]any, bool) {
	values, ok := v.(map[string]any)
	if !ok {
		r.refuse(key, "is not a table", fix)
	}
	return values, ok
}

func (r *reader) mode(key string, v any, allowed ...Mode) Mode {
	s, ok := v.(string)
	if ok && slices.Contains(allowed, Mode(s)) {
		return Mode(s)
	}
	var words []string
	for _, a := range allowed {
		words = append(words, fmt.Sprintf("%q", string(a)))
	}
	r.refuse(key, "is not a known word", "write one of "+strings.Join(words, ", "))
	return ""
}

// readType reads one table over t, which holds the built-in values, if any.
func (r *reader) readType(key string, t Type, values map[string]any) Type {
	for _, k := range slices.Sorted(maps.Keys(values)) {
		at := key + "." + quoteKey(k)
		switch v := values[k]; k {
		case "means":
			t.Means = r.sentence(at, v)
		case "merge":
			t.Merge = r.mode(at, v, Ask, Auto)
		case "paths":
			t.Paths = r.paths(at, v)
		case "dual_vendor":
			t.DualVendor = r.boolean(at, v)
		default:
			r.refuse(at, "is not a known key", "remove it, or use one of means, paths, merge, dual_vendor")
		}
	}
	// A key that is there but wrong is refused above.
	if _, ok := values["means"]; !ok && t.Means == "" {
		r.refuse(key+".means", "is missing", "write one sentence by which the reviewer recognises the type")
	}
	if _, ok := values["merge"]; !ok && t.Merge == "" {
		r.refuse(key+".merge", "is missing", `write "ask" if a person must approve such a change, or "auto"`)
	}
	return t
}

func (r *reader) sentence(key string, v any) string {
	s, ok := v.(string)
	breaks := func(c rune) bool { return unicode.IsControl(c) || unicode.In(c, unicode.Zl, unicode.Zp) }
	if !ok || strings.TrimSpace(s) == "" || strings.ContainsFunc(s, breaks) {
		r.refuse(key, "is not one line of text", "write one sentence in quotes")
	}
	return s
}

func (r *reader) boolean(key string, v any) bool {
	b, ok := v.(bool)
	if !ok {
		r.refuse(key, "is not a boolean", "write true or false")
		return false
	}
	return b
}

func (r *reader) paths(key string, v any) []string {
	const fix = `write it like ["a/**", "b/**"], or [] if the repository has no such files`
	list, ok := v.([]any)
	if !ok {
		r.refuse(key, "is not a list of strings", fix)
		return nil
	}
	out := []string{}
	for _, item := range list {
		g, ok := item.(string)
		if !ok {
			r.refuse(key, "is not a list of strings", fix)
			return nil
		}
		// A glob that silently matches nothing would let its type merge by itself.
		if rule, fix := glob.Check(g, "the files of the type"); rule != "" {
			r.refuse(key, rule, fix)
		}
		out = append(out, g)
	}
	return out
}
