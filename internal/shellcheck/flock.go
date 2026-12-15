package shellcheck

import (
	"path/filepath"
	"strings"
)

// RewriteFlock rewrites a command of the form `[VAR=value ...] flock [-x]
// <path> <cmd...>` for `spindle run --exclusive <path> -- <rewritten>`.
// rewritten is `env VAR=value ... <cmd...>`, or `<cmd...>` with no
// assignments, and lockPath is <path> unquoted. The assignments and <cmd...>
// are cut from cmd itself, so their quoting and $VAR text stay word for
// word. ok is false for any other form: a lock path that is not absolute and
// clean or holds a comma (spindle run --exclusive refuses it), a lock path
// with an expansion or glob ($, `, *, ?, [), other flock
// options such as -n, -w or -c, a redirection, keyword or wrapper, more than
// one command, or text after the last word such as "&" or a comment.
func RewriteFlock(cmd string) (rewritten string, lockPath string, ok bool) {
	cmds, err := lexCommands(cmd, 0)
	if err != nil {
		return "", "", false
	}
	var top []command
	for _, c := range cmds {
		if !c.nested {
			top = append(top, c)
		}
	}
	if len(top) != 1 {
		return "", "", false
	}
	c := top[0]
	words, spans := c.words, c.spans
	if len(spans) != len(words) || len(words) == 0 || strings.TrimSpace(cmd[:spans[0][0]]) != "" ||
		strings.TrimSpace(cmd[spans[len(spans)-1][1]:]) != "" {
		return "", "", false
	}
	raw := func(k int) string { return cmd[spans[k][0]:spans[k][1]] }
	i := 0
	for i < len(words) && assignRe.MatchString(raw(i)) {
		i++
	}
	assigns := i
	if i >= len(words) || filepath.Base(words[i]) != "flock" {
		return "", "", false
	}
	i++
	if i < len(words) && words[i] == "-x" {
		i++
	}
	if i+1 >= len(words) {
		return "", "", false
	}
	lockPath = words[i]
	// The lexer drops expansions from a word, so a lock path the shell would
	// expand or glob cannot be named as one literal path.
	if strings.ContainsAny(raw(i), "$`*?[") {
		return "", "", false
	}
	if !filepath.IsAbs(lockPath) || filepath.Clean(lockPath) != lockPath || strings.Contains(lockPath, ",") {
		return "", "", false
	}
	first := i + 1
	if strings.HasPrefix(words[first], "-") {
		return "", "", false
	}
	for _, w := range words[first:] {
		if redirOpRe.MatchString(w) || redirWordRe.MatchString(w) {
			return "", "", false
		}
	}
	body := cmd[spans[first][0]:spans[len(spans)-1][1]]
	if assigns == 0 {
		return body, lockPath, true
	}
	parts := []string{"env"}
	for k := 0; k < assigns; k++ {
		parts = append(parts, raw(k))
	}
	return strings.Join(append(parts, body), " "), lockPath, true
}

// shellQuote returns s as one shell word: unchanged when it holds only safe
// bytes, else in single quotes.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+=:@%,") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
