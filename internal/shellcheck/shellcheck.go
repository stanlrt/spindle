// Package shellcheck refuses raw flock, subagent background and watcher
// commands, and truncated spindle output in the agent's shell while a run is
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
	i := skipPrefix(words, 0)
	for i < len(words) {
		base := filepath.Base(words[i])
		switch {
		case base == "flock":
			return true, nil
		case base == "spindle" && i+1 < len(words) && words[i+1] == "run":
			return false, nil
		case shellNames[base]:
			if inner, ok := shellString(words[i:]); ok {
				return callsFlock(inner, depth+1)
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
		i = skipPrefix(words, skipWrapper(words, i, wr)+1)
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

// shortOutput lists the spindle commands whose output is short enough to read
// whole, and truncators lists the readers that would cut it.
var (
	shortOutput = map[string]bool{"next": true, "status": true}
	truncators  = map[string]bool{"head": true, "tail": true, "cut": true, "grep": true, "sed": true, "awk": true, "less": true, "more": true}
)

// PipesSpindleOutput reports whether cmd pipes `spindle next` or `spindle
// status` into head, tail, cut, grep, sed, awk, less or more, at any depth of
// nested shell strings and substitutions. err is non-nil when cmd cannot be
// parsed.
func PipesSpindleOutput(cmd string) (bool, error) {
	return pipesSpindleOutput(cmd, 0)
}

func pipesSpindleOutput(cmd string, depth int) (bool, error) {
	if depth > maxDepth {
		return false, nil
	}
	cmds, err := lexCommands(cmd, depth)
	if err != nil {
		return false, err
	}
	for _, c := range cmds {
		if isSpindleOutput(c.words) && readerTruncates(cmds, c) {
			return true, nil
		}
		if c.procSub != 0 && c.outer >= 0 && c.outer < len(cmds) {
			outer := cmds[c.outer]
			// "head <(spindle next)" reads the output, and so does a
			// truncator after "cat <(spindle next) |"; "spindle next >
			// >(head)" feeds it.
			if c.procSub == '<' && isSpindleOutput(c.words) && (truncators[baseOf(outer.words)] || passThrough[baseOf(outer.words)] && readerTruncates(cmds, outer)) ||
				c.procSub == '>' && (truncators[baseOf(c.words)] || readerTruncates(cmds, c)) && isSpindleOutput(outer.words) {
				return true, nil
			}
		}
		if inner, ok := shellString(c.words); ok {
			hit, err := pipesSpindleOutput(inner, depth+1)
			if err != nil {
				return false, err
			}
			if hit {
				return true, nil
			}
		}
	}
	return false, nil
}

// readerTruncates reports whether a truncator reads the output of c through
// its pipe chain, past readers that pass it on such as cat and tee.
func readerTruncates(cmds []command, c command) bool {
	for n := 0; c.pipeTo >= 0 && c.pipeTo < len(cmds) && n < len(cmds); n++ {
		c = cmds[c.pipeTo]
		if truncators[baseOf(c.words)] {
			return true
		}
	}
	return false
}

// passThrough lists the readers that write what they read, so a truncator
// after them still cuts the spindle output.
var passThrough = map[string]bool{"cat": true, "tee": true, "tac": true, "nl": true, "sort": true}

// IsSpindleWait reports whether every command of cmd is `spindle wait`.
func IsSpindleWait(cmd string) bool {
	cmds, err := lexCommands(cmd, 0)
	if err != nil || len(cmds) == 0 {
		return false
	}
	for _, c := range cmds {
		i := commandIndex(c.words)
		if i < 0 || filepath.Base(c.words[i]) != "spindle" || i+1 >= len(c.words) || c.words[i+1] != "wait" {
			return false
		}
	}
	return true
}

func isSpindleOutput(words []string) bool {
	i := commandIndex(words)
	return i >= 0 && filepath.Base(words[i]) == "spindle" && i+1 < len(words) && shortOutput[words[i+1]]
}

// baseOf returns the base name of the command that words runs, "" if none.
func baseOf(words []string) string {
	if i := commandIndex(words); i >= 0 {
		return filepath.Base(words[i])
	}
	return ""
}

// commandIndex returns the index of the word that names the command words
// runs, past assignments, keywords, redirections and wrappers; -1 if none.
func commandIndex(words []string) int {
	i := skipPrefix(words, 0)
	for i < len(words) {
		wr, ok := wrappers[filepath.Base(words[i])]
		if !ok {
			return i
		}
		i = skipPrefix(words, skipWrapper(words, i, wr)+1)
	}
	return -1
}

// skipPrefix returns the index of the first word at or after i that is not an
// assignment, a keyword or a redirection (with its target), or len(words).
func skipPrefix(words []string, i int) int {
	for i < len(words) {
		w := words[i]
		switch {
		case assignRe.MatchString(w), keywordWords[w]:
			i++
		case redirOpRe.MatchString(w):
			i += 2
		case redirWordRe.MatchString(w):
			i++
		default:
			return i
		}
	}
	return i
}

// shellString returns the script of `sh -c <script>` when words runs a shell
// that way.
func shellString(words []string) (string, bool) {
	i := commandIndex(words)
	if i < 0 || !shellNames[filepath.Base(words[i])] {
		return "", false
	}
	for j := i + 1; j+1 < len(words); j++ {
		a := words[j]
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") {
			return words[j+1], true
		}
		if !strings.HasPrefix(a, "-") {
			break
		}
	}
	return "", false
}
