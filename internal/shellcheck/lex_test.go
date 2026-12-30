package shellcheck

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
)

// flat renders commands as sorted "[a b]" strings so the test does not
// depend on where substitution commands land in the result.
func flat(cmds [][]string) []string {
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, fmt.Sprint(c))
	}
	sort.Strings(out)
	return out
}

func TestLex(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
		err  error
	}{
		{"semicolon", "a b; c", []string{"[a b]", "[c]"}, nil},
		{"and or", "x && y || z", []string{"[x]", "[y]", "[z]"}, nil},
		{"quotes", `'a b' "c d"`, []string{"[a b c d]"}, nil},
		{"dollar paren", "echo $(date)", []string{"[date]", "[echo $]"}, nil},
		{"backtick", "echo `id`", []string{"[echo $]", "[id]"}, nil},
		{"in double quotes", `echo "$(id)"`, []string{"[echo $]", "[id]"}, nil},
		{"backtick in double quotes", "echo \"`id`\"", []string{"[echo $]", "[id]"}, nil},
		{"comment", "a # b", []string{"[a]"}, nil},
		{"hash mid-word", "a#b c", []string{"[a#b c]"}, nil},
		{"nested", "echo $(echo $(id))", []string{"[echo $]", "[echo $]", "[id]"}, nil},
		{"quote in subst", `echo $(echo ")" 'x)')`, []string{"[echo $]", "[echo ) x)]"}, nil},
		{"newline", "a\nb", []string{"[a]", "[b]"}, nil},
		{"heredoc body", "git commit -F - <<EOF\nflock is refused\nEOF\necho ok", []string{"[echo ok]", "[git commit -F - <<EOF]"}, nil},
		{"heredoc bare operator", "cat << EOF\nflock x\nEOF\nls", []string{"[cat << EOF]", "[ls]"}, nil},
		{"heredoc strip tabs", "cat <<-'EOF'\n\tflock\n\tEOF\nls", []string{"[cat <<-EOF]", "[ls]"}, nil},
		{"heredoc unterminated", "cat <<EOF\nflock x", []string{"[cat <<EOF]"}, nil},
		{"here string", "cat <<< x\nls", []string{"[cat <<< x]", "[ls]"}, nil},
		{"quoted operator is not a here-doc", "echo \"<<x\"\nflock y\nls", []string{"[echo <<x]", "[flock y]", "[ls]"}, nil},
		{"arithmetic shift is not a here-doc", "(( y = 1<<2 ))\nflock x\nls", []string{"[flock x]", "[ls]", "[y = 1<<2]"}, nil},
		{"arithmetic shift before close", "((1<<2))\nflock x", []string{"[1<<2]", "[flock x]"}, nil},
		{"unbalanced single", "echo 'open", nil, errUnbalanced},
		{"unbalanced paren", "echo $(date", nil, errUnbalanced},
		{"unbalanced backtick", "echo `x", nil, errUnbalanced},
		{"unbalanced double", `echo "x`, nil, errUnbalanced},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := lex(tt.in, 0)
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
			if tt.err != nil {
				return
			}
			if g, w := strings.Join(flat(got), "|"), strings.Join(tt.want, "|"); g != w {
				t.Fatalf("lex(%q) = %s, want %s", tt.in, g, w)
			}
		})
	}
}

func TestLexDepthLimit(t *testing.T) {
	s := "id"
	for i := 0; i < maxDepth+3; i++ {
		s = "echo $(" + s + ")"
	}
	got, err := lex(s, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got {
		if len(c) == 1 && c[0] == "id" {
			t.Fatalf("innermost command lexed past maxDepth: %v", got)
		}
	}
	if got, err := lex("echo hi", maxDepth+1); got != nil || err != nil {
		t.Fatalf("lex past depth = %v, %v; want nil, nil", got, err)
	}
}

func TestLexPipeTo(t *testing.T) {
	cmds, err := lexCommands("a | b |& c; d", 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, c := range cmds {
		got = append(got, c.pipeTo)
	}
	if want := []int{1, 2, -1, -1}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("pipeTo = %v, want %v", got, want)
	}
}
