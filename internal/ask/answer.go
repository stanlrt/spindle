package ask

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/stanlrt/spindle/internal/tomlpos"
)

// Answer is the human's reply, read from the TOML front matter of an answer
// file. Choice is the option number; it is nil when the question has no
// options or none was given.
type Answer struct {
	Choice *int   `toml:"choice"`
	Note   string `toml:"note"`
	// Accept tells a human/fix-waves or human/parent-<id> step to accept the
	// open findings as they are and let the run continue.
	Accept bool `toml:"accept"`
}

// ParseAnswerFile reads the answer file at path. The file starts with TOML
// front matter between "+++" lines; the markdown after it is not read.
func ParseAnswerFile(path string) (*Answer, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("answer: %w", err)
	}
	lines := strings.Split(string(src), "\n")
	end, err := tomlpos.SplitFrontMatter(lines)
	switch {
	case errors.Is(err, tomlpos.ErrMissing):
		return nil, fmt.Errorf("answer: missing front matter")
	case err != nil:
		return nil, fmt.Errorf("answer: unterminated front matter")
	}
	// Body line k is file line k+1: the body starts after the opening fence.
	body := lines[1:end]
	var a Answer
	md, err := toml.Decode(strings.Join(body, "\n"), &a)
	if err != nil {
		return nil, decodeError("answer", 1, body, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		key := undecoded[0]
		line := tomlpos.KeyLine(body, key[len(key)-1])
		if line > 0 {
			line++
		}
		return nil, fail("answer", line, fmt.Sprintf("unknown key %q", key.String()))
	}
	return &a, nil
}

// CheckAnswer checks a against q. With options, a needs a choice in range;
// a note is optional. An open question needs a note and takes no choice.
func CheckAnswer(q *Question, a *Answer) error {
	n := len(q.Options)
	if n == 0 {
		if a.Choice != nil {
			return fmt.Errorf("answer: an open question takes no choice")
		}
		if blank(a.Note) {
			return fmt.Errorf("answer: open question needs a note")
		}
		return nil
	}
	if a.Choice == nil {
		return fmt.Errorf("answer: choice required (the question has options)")
	}
	if *a.Choice < 1 || *a.Choice > n {
		return fmt.Errorf("answer: choice %d out of range (1-%d)", *a.Choice, n)
	}
	return nil
}
