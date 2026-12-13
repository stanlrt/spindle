// Package ask is the structured question schema: a question to the human is
// a TOML file with options, each stating its pros, cons and consequences. The
// package parses, checks and renders questions; recording a question in run
// state belongs to the engine.
package ask

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
	"github.com/stanlrt/spindle/internal/model"
)

// maxSentenceWords is the longest sentence the checker accepts (spec §5.6).
const maxSentenceWords = 25

// Question is one question to the human. An open question has no options.
type Question struct {
	ID       string   `toml:"id"`
	Question string   `toml:"question"`
	Context  string   `toml:"context"`
	Options  []Option `toml:"option"`
}

// Option is one answer the human can choose.
type Option struct {
	Label        string       `toml:"label"`
	Summary      string       `toml:"summary"`
	Pros         []string     `toml:"pros"`
	Cons         []string     `toml:"cons"`
	Recommended  bool         `toml:"recommended"`
	Why          string       `toml:"why"`
	Consequences Consequences `toml:"consequences"`
}

// Consequences holds the per-dimension consequences of an option. At least
// one dimension must be given.
type Consequences struct {
	UserExperience string `toml:"user_experience"`
	Security       string `toml:"security"`
	Performance    string `toml:"performance"`
	Cost           string `toml:"cost"`
	Maintenance    string `toml:"maintenance"`
	Reversibility  string `toml:"reversibility"`
}

// dimension is one named consequence: key is its TOML key, name its
// rendered label.
type dimension struct {
	key  string
	name string
	text string
}

// dimensions lists the consequences in the order they render.
func (c Consequences) dimensions() []dimension {
	return []dimension{
		{"user_experience", "user experience", c.UserExperience},
		{"security", "security", c.Security},
		{"performance", "performance", c.Performance},
		{"cost", "cost", c.Cost},
		{"maintenance", "maintenance", c.Maintenance},
		{"reversibility", "reversibility", c.Reversibility},
	}
}

// Parse decodes a question from TOML. Undecoded keys are errors. Parse does
// not check the question; call Validate for that.
func Parse(src []byte) (*Question, error) {
	var q Question
	lines := strings.Split(string(src), "\n")
	md, err := toml.Decode(string(src), &q)
	if err != nil {
		return nil, decodeError("question", 0, lines, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		key := undecoded[0]
		return nil, fail("question", lineOf(lines, key[len(key)-1]), fmt.Sprintf("unknown key %q", key.String()))
	}
	return &q, nil
}

// ParseFile reads and decodes the question file at path. See Parse.
func ParseFile(path string) (*Question, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("question: %w", err)
	}
	return Parse(src)
}

// Validate returns every structural problem in q. Errors are grouped: field
// problems, then per-option problems, then the recommendation, then sentence
// length. An empty result means the question is valid.
func Validate(q *Question) []error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	switch {
	case q.ID == "":
		add("missing id")
	case !model.ValidSlug(q.ID):
		add("id %q is not kebab-case (at most 5 words)", q.ID)
	}
	if blank(q.Question) {
		add("missing question")
	}
	if blank(q.Context) {
		add("missing context")
	}
	if len(q.Options) == 1 {
		add("one option only: give two or more, or none for an open question")
	}

	labels := map[string]bool{}
	var recommended []int
	for i, o := range q.Options {
		n := i + 1
		key := strings.TrimSpace(o.Label)
		switch {
		case key == "":
			add("option %d: missing label", n)
		case labels[key]:
			add("option %d: duplicate label %q", n, o.Label)
		default:
			labels[key] = true
		}
		if blank(o.Summary) {
			add("option %d: missing summary", n)
		}
		if badList(o.Pros) {
			add("option %d: missing pros", n)
		}
		if badList(o.Cons) {
			add("option %d: missing cons", n)
		}
		if !anyDimension(o.Consequences) {
			add("option %d: no consequences (give at least one of: user_experience, security, performance, cost, maintenance, reversibility)", n)
		}
		switch {
		case o.Recommended:
			recommended = append(recommended, n)
			if blank(o.Why) {
				add("option %d: missing why", n)
			}
		case !blank(o.Why):
			add("option %d: why on an option that is not recommended", n)
		}
	}
	if len(q.Options) >= 2 {
		switch {
		case len(recommended) == 0:
			add("no recommended option")
		case len(recommended) > 1:
			add("more than one recommended option")
		case recommended[0] != 1:
			add("the recommended option must come first")
		}
	}

	check := func(field, text string) {
		for _, s := range sentences(text) {
			if words := strings.Fields(s); len(words) > maxSentenceWords {
				add("%s: sentence over %d words: \"%s...\"", field, maxSentenceWords, head(words, 8))
			}
		}
	}
	check("question", q.Question)
	check("context", q.Context)
	for i, o := range q.Options {
		n := i + 1
		check(fmt.Sprintf("option %d summary", n), o.Summary)
		for m, p := range o.Pros {
			check(fmt.Sprintf("option %d pros %d", n, m+1), p)
		}
		for m, c := range o.Cons {
			check(fmt.Sprintf("option %d cons %d", n, m+1), c)
		}
		check(fmt.Sprintf("option %d why", n), o.Why)
		for _, d := range o.Consequences.dimensions() {
			check(fmt.Sprintf("option %d %s", n, d.key), d.text)
		}
	}
	return errs
}

// sentences splits text at '.', '!' or '?' followed by a space or the end.
func sentences(text string) []string {
	var out []string
	var cur strings.Builder
	runes := []rune(text)
	for i, r := range runes {
		cur.WriteRune(r)
		if (r == '.' || r == '!' || r == '?') && (i+1 == len(runes) || unicode.IsSpace(runes[i+1])) {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	if !blank(cur.String()) {
		out = append(out, cur.String())
	}
	return out
}

// head joins the first n words of words with single spaces.
func head(words []string, n int) string {
	if len(words) > n {
		words = words[:n]
	}
	return strings.Join(words, " ")
}

func blank(s string) bool {
	return strings.TrimSpace(s) == ""
}

// badList reports whether a list has no items, or any blank item.
func badList(items []string) bool {
	if len(items) == 0 {
		return true
	}
	for _, s := range items {
		if blank(s) {
			return true
		}
	}
	return false
}

func anyDimension(c Consequences) bool {
	for _, d := range c.dimensions() {
		if !blank(d.text) {
			return true
		}
	}
	return false
}

// typeErrPattern matches a decoder type error: "toml: line N (last key \"k\"): msg".
var typeErrPattern = regexp.MustCompile(`^toml: line (\d+) \(last key "([^"]*)"\): (.*)$`)

// decodeError turns a decoder error into "<prefix>: line N: msg". offset is
// added to the decoder's line number when lines is a slice of a larger file.
func decodeError(prefix string, offset int, lines []string, err error) error {
	var pe toml.ParseError
	if errors.As(err, &pe) && pe.Position.Line > 0 {
		return fail(prefix, pe.Position.Line+offset, pe.Message)
	}
	if m := typeErrPattern.FindStringSubmatch(err.Error()); m != nil {
		n, _ := strconv.Atoi(m[1])
		return fail(prefix, n+offset, m[2]+": "+m[3])
	}
	return fmt.Errorf("%s: %s", prefix, err)
}

// fail formats "<prefix>: line N: msg", or "<prefix>: msg" when line is 0.
func fail(prefix string, line int, msg string) error {
	if line > 0 {
		return fmt.Errorf("%s: line %d: %s", prefix, line, msg)
	}
	return fmt.Errorf("%s: %s", prefix, msg)
}

// lineOf returns the 1-based line that assigns key or opens a table named
// key, or 0 when none does. It matches the bare key name anywhere in the
// file, so an unknown key whose name also appears in another table reports
// that table's line. The error text still names the full key path.
func lineOf(lines []string, key string) int {
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "["+key+"]" || t == "[["+key+"]]" {
			return i + 1
		}
		if rest, ok := strings.CutPrefix(t, key); ok && strings.HasPrefix(strings.TrimSpace(rest), "=") {
			return i + 1
		}
	}
	return 0
}
