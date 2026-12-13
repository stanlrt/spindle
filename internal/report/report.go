// Package report parses and validates the markdown reports that subagents
// write: TOML front matter between "+++" lines, then a free-form body.
package report

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/stanlrt/spindle/internal/model"
)

// Severity ranks a finding.
type Severity string

const (
	SeverityCritical  Severity = "critical"
	SeverityImportant Severity = "important"
	SeverityMinor     Severity = "minor"
)

// Valid reports whether s is a known severity.
func (s Severity) Valid() bool {
	switch s {
	case SeverityCritical, SeverityImportant, SeverityMinor:
		return true
	}
	return false
}

// Finding is one problem a reviewer cites. Line is nil when the key is
// absent; a non-nil Line must be >= 1. ID is optional; a re-review echoes
// the ID of an open finding it re-judges.
type Finding struct {
	ID       string   `toml:"id"`
	Severity Severity `toml:"severity"`
	Path     string   `toml:"path"`
	Line     *int     `toml:"line"`
	Summary  string   `toml:"summary"`
}

// Declined is one item a reviewer chose not to judge. Path and Reason are
// both required.
type Declined struct {
	Path   string `toml:"path"`
	Reason string `toml:"reason"`
}

// Report is a parsed subagent report.
type Report struct {
	Status       model.Status `toml:"status"`
	FilesChanged []string     `toml:"files_changed"`
	Tests        string       `toml:"tests"`
	Concerns     []string     `toml:"concerns"`
	Findings     []Finding    `toml:"finding"`
	Declined     []Declined   `toml:"declined"`
	Body         string       `toml:"-"`
}

const delimiter = "+++"

// decodeLineRE matches the plain-text form of a type-mismatch decode error,
// which is not a toml.ParseError.
var decodeLineRE = regexp.MustCompile(`^toml: line (\d+)(?: \(last key "[^"]*"\))?: (.*)$`)

// ParseFile reads and parses the report at path.
func ParseFile(path string) (*Report, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, src)
}

// Parse parses a report. name prefixes every error as "<name>:<line>: ".
func Parse(name string, src []byte) (*Report, error) {
	lines := strings.Split(string(src), "\n")
	if trimCR(lines[0]) != delimiter {
		return nil, fmt.Errorf("%s:1: missing front matter (first line must be +++)", name)
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if trimCR(lines[i]) == delimiter {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, fmt.Errorf("%s:1: unterminated front matter (no closing +++)", name)
	}

	fmLines := make([]string, 0, end-1)
	for _, l := range lines[1:end] {
		fmLines = append(fmLines, trimCR(l))
	}
	fm := strings.Join(fmLines, "\n")
	var r Report
	md, err := toml.Decode(fm, &r)
	if err != nil {
		// Front matter line 1 is file line 2.
		var pe toml.ParseError
		if errors.As(err, &pe) {
			return nil, fmt.Errorf("%s:%d: front matter: %s", name, pe.Position.Line+1, pe.Message)
		}
		return nil, frontMatterError(name, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		k := undecoded[0]
		line := keyLine(lines[:end], k[len(k)-1])
		return nil, fmt.Errorf("%s:%d: unknown key %s", name, line, k.String())
	}
	if r.Status == "" {
		return nil, fmt.Errorf("%s:1: missing status", name)
	}

	r.Body = strings.Join(lines[end+1:], "\n")
	return &r, nil
}

// keyLine returns the 1-based file line of the first "key =" or table
// header ("[key]" / "[[key]]") line for key, or 1.
func keyLine(lines []string, key string) int {
	q := regexp.QuoteMeta(key)
	re := regexp.MustCompile(`^\s*(\[\[?\s*"?` + q + `"?\s*\]\]?|"?` + q + `"?\s*=)`)
	for i := 1; i < len(lines); i++ {
		if re.MatchString(lines[i]) {
			return i + 1
		}
	}
	return 1
}

// frontMatterError locates a TOML decode error that is not a ParseError.
func frontMatterError(name string, err error) error {
	if m := decodeLineRE.FindStringSubmatch(err.Error()); m != nil {
		n, _ := strconv.Atoi(m[1])
		return fmt.Errorf("%s:%d: front matter: %s", name, n+1, m[2])
	}
	return fmt.Errorf("%s:1: front matter: %s", name, strings.TrimPrefix(err.Error(), "toml: "))
}

func trimCR(s string) string {
	return strings.TrimSuffix(s, "\r")
}

// Validate checks r against the schema for role. allowed lists the statuses
// the calling step accepts.
func Validate(r *Report, role model.Role, allowed []model.Status) error {
	switch role {
	case model.RoleImplementer, model.RoleFixer:
		return validateWriter(r, allowed)
	case model.RolePlanReviewer, model.RoleTaskReviewer, model.RoleFinalReviewer,
		model.RoleRefactorReviewer, model.RolePlanConsultant:
		return validateReviewer(r, allowed)
	case model.RoleUIText, model.RoleUIVision, model.RoleController:
		return fmt.Errorf("role %s has no report schema", role)
	}
	return fmt.Errorf("role %s has no report schema", role)
}

func checkStatus(s model.Status, allowed []model.Status) error {
	for _, a := range allowed {
		if s == a {
			return nil
		}
	}
	names := make([]string, len(allowed))
	for i, a := range allowed {
		names[i] = string(a)
	}
	list := strings.Join(names, ", ")
	if len(allowed) == 0 {
		list = "none"
	}
	return fmt.Errorf("status %s not allowed for this step (allowed: %s)", s, list)
}

func validateWriter(r *Report, allowed []model.Status) error {
	if err := checkStatus(r.Status, allowed); err != nil {
		return err
	}
	if len(r.Findings) > 0 {
		return errors.New("writer report has findings")
	}
	if len(r.Declined) > 0 {
		return errors.New("writer report has declined")
	}
	if (r.Status == model.StatusDone || r.Status == model.StatusDoneWithConcerns) &&
		strings.TrimSpace(r.Tests) == "" {
		return errors.New("writer report needs tests")
	}
	return nil
}

func validateReviewer(r *Report, allowed []model.Status) error {
	if err := checkStatus(r.Status, allowed); err != nil {
		return err
	}
	switch {
	case len(r.FilesChanged) > 0:
		return errors.New("reviewer report has files_changed")
	case strings.TrimSpace(r.Tests) != "":
		return errors.New("reviewer report has tests")
	case len(r.Concerns) > 0:
		return errors.New("reviewer report has concerns")
	}
	for i, f := range r.Findings {
		n := i + 1
		switch {
		case !f.Severity.Valid():
			return fmt.Errorf("finding %d: severity %s is not critical|important|minor", n, f.Severity)
		case f.Path == "":
			return fmt.Errorf("finding %d: missing path", n)
		case f.Summary == "":
			return fmt.Errorf("finding %d: missing summary", n)
		case f.Line != nil && *f.Line < 1:
			return fmt.Errorf("finding %d: line must be >= 1", n)
		}
	}
	for i, d := range r.Declined {
		n := i + 1
		switch {
		case d.Path == "":
			return fmt.Errorf("declined %d: missing path", n)
		case d.Reason == "":
			return fmt.Errorf("declined %d: missing reason", n)
		}
	}
	switch r.Status {
	case model.StatusPass:
		if len(r.Findings) > 0 {
			return errors.New("status pass with findings")
		}
	case model.StatusPassMinor:
		if !r.Has(SeverityMinor) || r.Has(SeverityCritical) || r.Has(SeverityImportant) {
			return errors.New("status pass-minor needs a minor finding and no critical or important one")
		}
	case model.StatusFail:
		if !r.Has(SeverityCritical) && !r.Has(SeverityImportant) {
			return errors.New("status fail needs a critical or important finding")
		}
	case model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext,
		model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext,
		model.StatusFixed, model.StatusNeedsHuman, model.StatusReplan, model.StatusGuidance,
		model.StatusReplanned, model.StatusAnswered, model.StatusStopped, model.StatusMerged,
		model.StatusAbandoned:
		// Writer and answer statuses carry no reviewer finding rule.
	}
	return nil
}

// CitedPaths returns the sorted, de-duplicated paths of all findings.
func (r *Report) CitedPaths() []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range r.Findings {
		if !seen[f.Path] {
			seen[f.Path] = true
			out = append(out, f.Path)
		}
	}
	sort.Strings(out)
	return out
}

// Has reports whether any finding has severity sev.
func (r *Report) Has(sev Severity) bool {
	for _, f := range r.Findings {
		if f.Severity == sev {
			return true
		}
	}
	return false
}
