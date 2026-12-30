package glob

import (
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	for _, g := range []string{
		"a", "a/", "a/**", "**", "**/*.sql", "app/[id]/page", "a.b/c",
		// A backslash that is an escape.
		`\!a`, `\:a`, `\{a,b\}`, `{a\,b}`, `a\*.go`, `a\?`, `app/\[id\]/page`, `a\\b`, `a/[a\-z]`, `a/[\!\]a]`, `[*]*`,
	} {
		if rule, fix := Check(g, "x"); rule != "" || fix != "" {
			t.Errorf("Check(%q) = %q, %q", g, rule, fix)
		}
	}
	const separator = "holds a backslash that looks like a separator of folders"
	for _, tc := range []struct{ glob, rule, fix string }{
		{"", "an empty glob matches the whole repository", `write "**"`},
		{" ", "an empty glob matches the whole repository", `write "**"`},
		{" a", "starts or ends with a blank", `write "a"`},
		{"!a", "cannot leave files out", "list only the files of the type, or write"},
		{":(glob)a", "is a pathspec of git", "write only the path"},
		{"/a", "leaves the repository", "write a path relative"},
		{"..", "leaves the repository", "write a path relative"},
		{"a/../../b", "leaves the repository", "write a path relative"},
		{".", "matches nothing", `write "**"`},
		{"./a", "matches nothing", `write "a"`},
		{"a//b", "matches nothing", `write "a/b"`},
		{"a/../b", "matches nothing", `write "b"`},
		{"**/", "matches nothing", `write "**"`},
		{"a/**/", "matches nothing", `write "a/**"`},
		{"a*/", "matches nothing", `write "a*/**"`},
		{"a[", "is malformed", `close each "["`},
		{"{a,b}/**", "lists alternatives in braces", "write one glob for each"},

		{`internal\auth\**`, separator, `write "/" between folders`},
		{`auth\**`, separator, `write "/" between folders`},
		{`auth\**\*.go`, separator, `write "/" between folders`},
		{`internal\auth`, separator, `write "/" between folders`},
		{`auth\`, separator, `write "/" between folders`},
		{`auth\/a`, separator, `write "/" between folders`},
		{`app\(group)`, separator, `write "/" between folders`},
		{`a\\\b`, separator, `write "/" between folders`}, // an escaped backslash before one that is not
		{`internal\été`, separator, `write "/" between folders`},
	} {
		rule, fix := Check(tc.glob, "the files of the type")
		if !strings.Contains(rule, tc.rule) || !strings.HasPrefix(fix, tc.fix) {
			t.Errorf("Check(%q) = %q, %q\nwant %q, %q", tc.glob, rule, fix, tc.rule, tc.fix)
		}
	}
}
