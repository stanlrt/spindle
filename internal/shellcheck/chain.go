package shellcheck

import "strings"

// RewriteFlockChain applies RewriteFlock to each segment of a top-level `&&`
// chain, such as a parent check's `<integration test> && <scoped gate>`. A
// segment that cannot call flock (CallsFlock, which sees wrappers, subshells
// and `sh -c` strings) stays as is. ok is true only when at least one segment
// takes a lock, every segment that calls flock is one RewriteFlock accepts,
// and all of them take the same lock path; the rewritten chain then holds no
// flock. A chain with two lock paths or a flock RewriteFlock refuses (a
// relative path, say) stays raw.
func RewriteFlockChain(cmd string) (rewritten string, lockPath string, ok bool) {
	segs, err := chainSegments(cmd)
	if err != nil {
		return "", "", false
	}
	out := make([]string, len(segs))
	for i, seg := range segs {
		calls, err := CallsFlock(seg)
		if err != nil {
			return "", "", false
		}
		if !calls {
			out[i] = seg
			continue
		}
		r, p, segOK := RewriteFlock(seg)
		if !segOK || (lockPath != "" && p != lockPath) {
			return "", "", false
		}
		out[i], lockPath = r, p
	}
	if lockPath == "" {
		return "", "", false
	}
	return strings.Join(out, " && "), lockPath, true
}

// chainSegments splits cmd at each `&&` that joins two top-level commands
// and sits outside any group: the lexer finds the commands, and only a gap
// of whitespace, parentheses and one `&&` between two commands is a link.
// A `&&` inside quotes, a subshell, a comment or after a `;` or `|` does not
// split. Each segment is trimmed.
func chainSegments(cmd string) ([]string, error) {
	cmds, err := lexCommands(cmd, 0)
	if err != nil {
		return nil, err
	}
	var tops []command
	for _, c := range cmds {
		if !c.nested {
			tops = append(tops, c)
		}
	}
	var segs []string
	start := 0
	for k := 0; k+1 < len(tops); k++ {
		a, b := tops[k], tops[k+1]
		if len(a.spans) == 0 || len(b.spans) == 0 {
			continue
		}
		gapStart, gapEnd := a.spans[len(a.spans)-1][1], b.spans[0][0]
		if gapStart > gapEnd {
			continue
		}
		gap := cmd[gapStart:gapEnd]
		if strings.Count(gap, "&&") != 1 || strings.Map(dropGroupChars, gap) != "&&" {
			continue
		}
		at := strings.Index(gap, "&&")
		// The ")" of a group that a has closed in the gap ends a's segment.
		if len(a.group)-strings.Count(gap[:at], ")") != 0 {
			continue
		}
		segs = append(segs, strings.TrimSpace(cmd[start:gapStart+at]))
		start = gapStart + at + 2
	}
	return append(segs, strings.TrimSpace(cmd[start:])), nil
}

// dropGroupChars maps the characters a gap may hold besides `&&` to nothing.
func dropGroupChars(r rune) rune {
	if strings.ContainsRune(" \t\r\n()", r) {
		return -1
	}
	return r
}

// HasPipe reports whether cmd pipes one command's output into another: a
// `|` or `|&` the lexer finds outside quotes, at any level. err is non-nil
// when cmd cannot be parsed.
func HasPipe(cmd string) (bool, error) {
	cmds, err := lexCommands(cmd, 0)
	if err != nil {
		return false, err
	}
	for _, c := range cmds {
		if c.pipeTo >= 0 {
			return true, nil
		}
	}
	return false, nil
}

// FlockAllowed reports whether a plan command may call flock: a command that
// does not call it is allowed, and one that does must start with `flock
// <abs path>` (RewriteFlock takes its first `&&` segment) and be one chain
// RewriteFlockChain accepts. err is non-nil when cmd cannot be parsed.
func FlockAllowed(cmd string) (bool, error) {
	calls, err := CallsFlock(cmd)
	if err != nil || !calls {
		return err == nil, err
	}
	segs, err := chainSegments(cmd)
	if err != nil {
		return false, err
	}
	if _, _, ok := RewriteFlock(segs[0]); !ok {
		return false, nil
	}
	_, _, ok := RewriteFlockChain(cmd)
	return ok, nil
}
