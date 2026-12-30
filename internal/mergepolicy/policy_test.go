package mergepolicy

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// example is the one of the spec.
const example = `
max_tasks = 2            # a key of another reader
merge = "by-type"

[types.login]
means = "Sign-in, sessions, permissions and secrets"
paths = ["internal/auth/**"]
merge = "ask"

[types.payments]
means = "Prices, charges, refunds and invoices"
paths = []
merge = "ask"

[types.migrations]
means = "Changes to stored data or its format"
merge = "ask"

[types.gates]
paths = ["ci/**"]
merge = "ask"
`

func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	var settings map[string]any
	if _, err := toml.Decode(text, &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func policy(t *testing.T, text string) Policy {
	t.Helper()
	p, problems := Read(decode(t, text))
	if len(problems) > 0 {
		t.Fatalf("problems = %q", problems)
	}
	return p
}

func TestReadExample(t *testing.T) {
	means := builtIn()
	want := Policy{Merge: ByType, Types: []Type{
		{Name: "gates", Means: means["gates"].Means, Paths: []string{"ci/**"}, Merge: Ask},
		{Name: "login", Means: "Sign-in, sessions, permissions and secrets", Paths: []string{"internal/auth/**"}, Merge: Ask},
		{Name: "migrations", Means: "Changes to stored data or its format", Merge: Ask},
		{Name: "payments", Means: "Prices, charges, refunds and invoices", Paths: []string{}, Merge: Ask},
	}}
	if got := policy(t, example); !reflect.DeepEqual(got, want) {
		t.Errorf("Read = %+v\nwant %+v", got, want)
	}
}

func TestDefaults(t *testing.T) {
	for name, text := range map[string]string{"no keys": "", "empty table": "[types]"} {
		t.Run(name, func(t *testing.T) {
			p := policy(t, text)
			if p.Merge != ByType {
				t.Errorf("merge = %q", p.Merge)
			}
			var names []string
			for _, typ := range p.Types {
				names = append(names, typ.Name)
				if typ.Merge != Ask || typ.Means == "" {
					t.Errorf("%+v does not ask, or has no sentence", typ)
				}
			}
			if want := []string{"gates", "login", "migrations", "payments"}; !slices.Equal(names, want) {
				t.Errorf("types = %q, want %q", names, want)
			}
		})
	}
	if p, problems := Read(nil); len(problems) > 0 || len(p.Types) != 4 {
		t.Errorf("without a file: %+v, %q", p, problems)
	}
}

func TestTableKeepsTheDefaultsItDoesNotName(t *testing.T) {
	p := policy(t, "[types.login]\npaths = [\"auth/**\"]\ndual_vendor = true\n[types.payments]\nmerge = \"auto\"")
	for _, typ := range p.Types {
		switch typ.Name {
		case "login":
			if typ.Merge != Ask || typ.Means == "" || !slices.Equal(typ.Paths, []string{"auth/**"}) || !typ.DualVendor {
				t.Errorf("login = %+v", typ)
			}
		case "payments":
			if typ.Merge != Auto || typ.Means == "" || typ.Paths != nil || typ.DualVendor {
				t.Errorf("payments = %+v", typ)
			}
		}
	}
}

func TestWithoutPaths(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{"defaults", "", []string{"login", "migrations", "payments"}},
		{"an empty list ends the warning", example, []string{"migrations"}},
		{"own type", example + "[types.api]\nmeans = \"The public API\"\nmerge = \"ask\"", []string{"api", "migrations"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := policy(t, tc.text).WithoutPaths(); !slices.Equal(got, tc.want) {
				t.Errorf("WithoutPaths = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRefusals(t *testing.T) {
	const word = `write one of "by-type", "auto", "ask"`
	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{"unknown mode", `merge = "always"`, []string{"merge: is not a known word; " + word}},
		{"mode of another type", "merge = true", []string{"merge: is not a known word; " + word}},
		{"empty mode", `merge = ""`, []string{"merge: is not a known word; " + word}},
		{"merge in another case", `Merge = "ask"`, []string{`Merge: is not a known key; write "merge" in lower case`}},
		{"types in another case", "[TYPES.login]\nmerge = \"ask\"", []string{`TYPES: is not a known key; write "types" in lower case`}},
		{"a key in both cases", "merge = \"auto\"\nMERGE = \"ask\"", []string{"MERGE: is not a known key"}},
		{"by-type for a type", "[types.login]\nmerge = \"by-type\"", []string{`types.login.merge: is not a known word; write one of "ask", "auto"`}},
		{"types is no table", `types = ["login"]`, []string{"types: is not a table"}},
		{"a type is no table", "[types]\nlogin = \"ask\"", []string{"types.login: is not a table"}},
		{"a type is a list", "[[types.login]]\nmerge = \"auto\"", []string{"types.login: is not a table"}},
		{"unknown key", "[types.login]\npath = [\"a\"]", []string{"types.login.path: is not a known key; remove it, or use one of means, paths, merge, dual_vendor"}},
		{"dual_vendor non-bool", "[types.login]\ndual_vendor = \"yes\"", []string{"types.login.dual_vendor: is not a boolean; write true or false"}},
		{"key in another case", "[types.login]\nMerge = \"auto\"", []string{"types.login.Merge: is not a known key"}},
		{"name in another case", "[types.Login]\nmerge = \"auto\"", []string{`types: "Login" is not a kebab-case name`}},
		{"a wrong name hides no other problem", "[types.Login]\nmerge = \"x\"\nfoo = 1",
			[]string{`types: "Login" is not a kebab-case name`, "types.Login.foo: is not a known key", "types.Login.merge: is not a known word"}},
		{"a wrong name of an own type", "[types.\"a\\u001b b\"]\npaths = 1\n\"c d\" = 1",
			[]string{`types: "a\x1b b" is not a kebab-case name`, `types."a\x1b b"."c d": is not a known key`, `types."a\x1b b".paths: is not a list of strings`,
				`types."a\x1b b".means: is missing`, `types."a\x1b b".merge: is missing`}},
		{"a wrong name of what is no table", "[types]\nLogin = 1", []string{`types: "Login" is not a kebab-case name`, "types.Login: is not a table"}},
		{"own type without its keys", "[types.api]\npaths = [\"api/**\"]", []string{"types.api.means: is missing", "types.api.merge: is missing"}},
		{"blank sentence", "[types.login]\nmeans = \" \"", []string{"types.login.means: is not one line of text"}},
		{"sentence with an escape character", "[types.login]\nmeans = \"a\\u001bb\"", []string{"types.login.means: is not one line of text"}},
		{"sentence with a line separator", "[types.login]\nmeans = \"a\\u2028b\"", []string{"types.login.means: is not one line of text"}},
		{"sentence with a paragraph separator", "[types.login]\nmeans = \"a\\u2029b\"", []string{"types.login.means: is not one line of text"}},
		{"sentence is a number", "[types.api]\nmeans = 1\nmerge = \"ask\"", []string{"types.api.means: is not one line of text"}},
		{"paths is a string", "[types.login]\npaths = \"a\"", []string{"types.login.paths: is not a list of strings"}},
		{"paths holds a number", "[types.login]\npaths = [\"a\", 1]", []string{"types.login.paths: is not a list of strings"}},
		{"all at once, in order", "merge = 1\n[types.b]\n[types.a]\nmerge = \"ask\"",
			[]string{"merge: ", "types.a.means: is missing", "types.b.means: is missing", "types.b.merge: is missing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, problems := Read(decode(t, tc.text))
			if len(problems) != len(tc.want) {
				t.Fatalf("problems = %q, want %q", problems, tc.want)
			}
			for i, problem := range problems {
				if !strings.HasPrefix(problem.Error(), File+": "+tc.want[i]) || problem.Fix == "" {
					t.Errorf("problem = %q, want %q", problem.Error(), tc.want[i])
				}
			}
			if !reflect.DeepEqual(p, Policy{}) {
				t.Errorf("policy = %+v beside a problem", p)
			}
		})
	}
}

// The rules themselves are those of glob.Check.
func TestGlobs(t *testing.T) {
	_, problems := Read(decode(t, `[types.login]
paths = ["./auth", "ok", 'internal\auth\**', "!x"]`))
	var got []string
	for _, p := range problems {
		got = append(got, p.Key+": "+p.Rule+"; "+p.Fix)
	}
	want := []string{
		`types.login.paths: glob "./auth" matches nothing in this form; write "auth"`,
		`types.login.paths: glob "internal\\auth\\**" holds a backslash that looks like a separator of folders; write "/" between folders. If the backslash is an escape, remove it, or write "[*]" for a star`,
		`types.login.paths: glob "!x" cannot leave files out; list only the files of the type, or write "\\!x" if the name starts with that character`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("problems = %q\nwant %q", got, want)
	}
}
