// Package shellcheck refuses raw flock in the agent's shell while a run is
// active (spec 3.5).
package shellcheck

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	assignRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	redirOpRe    = regexp.MustCompile(`^[0-9]*(>>?|<|>&|<&|&>|>\|)$`)
	redirWordRe  = regexp.MustCompile(`^[0-9]*[<>]`)
	shellNames   = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true}
	keywordWords = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true, "!": true, "{": true}
)

// wrapper describes a command that runs its argument: the options that take
// a value, how many positional words precede the wrapped command, and
// whether NAME=value words follow the options.
type wrapper struct {
	argOpts    map[string]bool
	positional int
	assigns    bool
}

func opts(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

var wrappers = map[string]wrapper{
	"sudo":    {argOpts: opts("-u", "-g", "-h", "-p", "-C", "-D", "-R", "-T", "-U", "-r", "-t", "--user", "--group", "--host", "--prompt", "--chdir"), assigns: true},
	"env":     {argOpts: opts("-u", "-C", "-S", "--unset", "--chdir", "--split-string"), assigns: true},
	"nice":    {argOpts: opts("-n", "--adjustment")},
	"nohup":   {},
	"timeout": {argOpts: opts("-s", "-k", "--signal", "--kill-after"), positional: 1},
	"exec":    {argOpts: opts("-a")},
	"command": {},
	"time":    {argOpts: opts("-f", "-o", "--format", "--output")},
	"setsid":  {},
	"stdbuf":  {argOpts: opts("-i", "-o", "-e", "--input", "--output", "--error")},
	"ionice":  {argOpts: opts("-c", "-n", "-p", "-P", "-u", "--class", "--classdata")},
	"xargs":   {argOpts: opts("-n", "-I", "-L", "-P", "-d", "-E", "-s", "-a", "--max-args", "--replace", "--max-lines", "--max-procs", "--delimiter", "--eof", "--max-chars", "--arg-file")},
}

// CallsFlock reports whether cmd reaches flock in command position outside
// the argv of `spindle run`. err is non-nil when cmd cannot be parsed.
func CallsFlock(cmd string) (bool, error) {
	return callsFlock(cmd, 0)
}

func callsFlock(cmd string, depth int) (bool, error) {
	if depth > maxDepth {
		return false, nil
	}
	cmds, err := lex(cmd, depth)
	if err != nil {
		return false, err
	}
	for _, words := range cmds {
		hit, err := wordsCallFlock(words, depth)
		if err != nil {
			return false, err
		}
		if hit {
			return true, nil
		}
	}
	return false, nil
}

// wordsCallFlock inspects one simple command.
func wordsCallFlock(words []string, depth int) (bool, error) {
	for i := 0; i < len(words); i++ {
		w := words[i]
		base := filepath.Base(w)
		switch {
		case assignRe.MatchString(w), keywordWords[w]:
			continue
		case redirOpRe.MatchString(w):
			i++
			continue
		case redirWordRe.MatchString(w):
			continue
		case base == "flock":
			return true, nil
		case base == "spindle" && i+1 < len(words) && words[i+1] == "run":
			return false, nil
		case shellNames[base]:
			for j := i + 1; j+1 < len(words); j++ {
				a := words[j]
				if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
					return callsFlock(words[j+1], depth+1)
				}
				if !strings.HasPrefix(a, "-") {
					break
				}
			}
			return false, nil
		}
		wr, ok := wrappers[base]
		if !ok {
			return false, nil
		}
		if base == "command" && i+1 < len(words) && (words[i+1] == "-v" || words[i+1] == "-V") {
			return false, nil
		}
		i = skipWrapper(words, i, wr)
	}
	return false, nil
}

// skipWrapper returns the index of the last word that belongs to the wrapper
// at words[i].
func skipWrapper(words []string, i int, wr wrapper) int {
	j := i + 1
opts:
	for j < len(words) {
		a := words[j]
		switch {
		case a == "--":
			j++
			break opts
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if wr.argOpts[a] {
				j++
			}
			j++
		default:
			break opts
		}
	}
	for n := 0; n < wr.positional && j < len(words); n++ {
		j++
	}
	for wr.assigns && j < len(words) && assignRe.MatchString(words[j]) {
		j++
	}
	return j - 1
}
