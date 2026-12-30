package shellcheck

import (
	"strings"
	"testing"
)

func TestRewriteFlock(t *testing.T) {
	for _, tc := range []struct{ in, cmd, path string }{
		{`flock /tmp/x.lock go test ./...`, `go test ./...`, "/tmp/x.lock"},
		{`flock -x /tmp/x.lock make`, `make`, "/tmp/x.lock"},
		{`/usr/bin/flock /tmp/x.lock true`, `true`, "/tmp/x.lock"},
		{"  flock /tmp/x.lock true \n", `true`, "/tmp/x.lock"},
		{`FOO=1 BAR="a b" flock /tmp/x.lock go test ./...`, `env FOO=1 BAR="a b" go test ./...`, "/tmp/x.lock"},
		{`X='a  b' Y=a\ b flock /tmp/x.lock printenv X`, `env X='a  b' Y=a\ b printenv X`, "/tmp/x.lock"},
		{`PATH=/home/u/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 flock /tmp/go-heavy.lock go test ./internal/shellcheck/ ./internal/jobs/`,
			`env PATH=/home/u/go/bin:$PATH GOFLAGS=-p=1 GOMAXPROCS=2 go test ./internal/shellcheck/ ./internal/jobs/`, "/tmp/go-heavy.lock"},
		{`flock /tmp/x.lock sh -c 'echo "$HOME"  done'`, `sh -c 'echo "$HOME"  done'`, "/tmp/x.lock"},
		{`flock /tmp/x.lock go test $(go list ./... | grep -v vendor)`, `go test $(go list ./... | grep -v vendor)`, "/tmp/x.lock"},
		{`flock '/tmp/my lock' make`, `make`, "/tmp/my lock"},
		{`flock /tmp/x.lock "$CC" -o out`, `"$CC" -o out`, "/tmp/x.lock"},
	} {
		cmd, path, ok := RewriteFlock(tc.in)
		if !ok || cmd != tc.cmd || path != tc.path {
			t.Errorf("RewriteFlock(%q) = %q, %q, %v; want %q, %q, true", tc.in, cmd, path, ok, tc.cmd, tc.path)
		}
	}
}

func TestRewriteFlockRefusesOtherForms(t *testing.T) {
	for _, in := range []string{
		`flock x.lock make`,
		`flock rel/x.lock make`,
		`flock ~/x.lock make`,
		`flock $HOME/x.lock make`,
		`flock /tmp/$X.lock make`,
		`flock "/tmp/$X.lock" make`,
		`flock /tmp/$(id -u).lock make`,
		"flock /tmp/`id -u`.lock make",
		`flock /tmp/*.lock make`,
		`flock /tmp/x?.lock make`,
		`flock /tmp/[ab].lock make`,
		`flock /tmp/../x.lock make`,
		`flock /tmp/a,b.lock make`,
		`flock -n /tmp/x.lock make`,
		`flock -w 5 /tmp/x.lock make`,
		`flock -s /tmp/x.lock make`,
		`flock /tmp/x.lock -c 'make'`,
		`flock /tmp/x.lock`,
		`flock`,
		`flock 9`,
		`flock /tmp/x.lock make &`,
		`flock /tmp/x.lock make | tee log`,
		`flock /tmp/x.lock make && echo ok`,
		`flock /tmp/x.lock make; echo ok`,
		`flock /tmp/x.lock make > log`,
		`flock /tmp/x.lock make 2>&1`,
		`2>/dev/null flock /tmp/x.lock make`,
		`flock /tmp/x.lock make # note`,
		`cd x && flock /tmp/x.lock make`,
		`nice flock /tmp/x.lock make`,
		`env FOO=1 flock /tmp/x.lock make`,
		`"FOO=1" flock /tmp/x.lock make`,
		`sh -c 'flock /tmp/x.lock make'`,
		`(flock /tmp/x.lock make)`,
		`flock 'x`,
		`go test ./...`,
		``,
	} {
		if cmd, path, ok := RewriteFlock(in); ok {
			t.Errorf("RewriteFlock(%q) = %q, %q, true; want false", in, cmd, path)
		}
	}
}

func TestLexSpansCutRawWords(t *testing.T) {
	in := `A="x y" b\ c 'd' $(e f) g<(h) "i"j`
	cmds, err := lexCommands(in, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range cmds {
		if c.nested {
			continue
		}
		if len(c.spans) != len(c.words) {
			t.Fatalf("spans %v for words %q", c.spans, c.words)
		}
		for _, sp := range c.spans {
			got = append(got, in[sp[0]:sp[1]])
		}
	}
	want := []string{`A="x y"`, `b\ c`, `'d'`, `$(e f)`, `g`, `<(h)`, `"i"j`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("raw words = %q, want %q", got, want)
	}
}

func TestFlockRefusalNamesRewrite(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`FOO='a b' flock /tmp/x.lock make`, flockRefused + `/tmp/x.lock -- env FOO='a b' make`},
		{`flock -x /tmp/go-heavy.lock go test ./...`, flockRefused + `/tmp/go-heavy.lock -- go test ./...`},
		{`flock '/tmp/my lock' make`, flockRefused + `'/tmp/my lock' -- make`},
		{`flock x.lock make`, flockMessage},
		{`flock -n /tmp/x.lock make`, flockMessage},
		{`bash -c 'flock /tmp/x.lock make'`, flockMessage},
	} {
		if got := refusal(Call{Command: tc.in}); got != tc.want {
			t.Errorf("refusal(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if !strings.Contains(flockMessage, "absolute lock path") {
		t.Errorf("flockMessage %q does not ask for an absolute path", flockMessage)
	}
}
