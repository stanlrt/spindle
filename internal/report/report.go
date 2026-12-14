// Package report parses and validates the markdown reports that subagents
// write: TOML front matter between "+++" lines, then a free-form body.
package report

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/tomlpos"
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
	Tests        string       `toml:"-"` // decoded from a string or a list; see Parse
	Concerns     []string     `toml:"concerns"`
	Findings     []Finding    `toml:"finding"`
	Declined     []Declined   `toml:"declined"`
	Friction     []string     `toml:"friction"`
	Body         string       `toml:"-"`
}

// ParseFile reads and parses the report at path. Errors print the writer
// skeleton; use ParseFileFor for a reviewer role.
func ParseFile(path string) (*Report, error) {
	return ParseFileFor(path, model.RoleImplementer, writerStatuses)
}

// ParseFileFor reads and parses the report at path. Front matter errors end
// with the skeleton for role.
func ParseFileFor(path string, role model.Role, statuses []model.Status) (*Report, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseFor(path, src, role, statuses)
}

// Parse parses a report. name prefixes every error as "<name>:<line>: ".
// Front matter errors end with the writer skeleton.
func Parse(name string, src []byte) (*Report, error) {
	return ParseFor(name, src, model.RoleImplementer, writerStatuses)
}

var writerStatuses = []model.Status{
	model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext,
	model.StatusBlockedReasoning, model.StatusBlockedDesign, model.StatusNeedsContext,
}

// isWriter reports whether role writes a writer report (files_changed, tests).
func isWriter(role model.Role) bool {
	switch role {
	case model.RoleImplementer, model.RoleFixer:
		return true
	case model.RolePlanReviewer, model.RoleTaskReviewer, model.RoleFinalReviewer,
		model.RoleRefactorReviewer, model.RolePlanConsultant:
		return false
	case model.RoleUIText, model.RoleUIVision, model.RoleController:
		return true
	}
	return true
}

// Skeleton returns the front matter a report for role must give. status lists
// the allowed statuses joined with " | ".
func Skeleton(role model.Role, statuses []model.Status) string {
	names := make([]string, len(statuses))
	for i, s := range statuses {
		names[i] = string(s)
	}
	var b strings.Builder
	b.WriteString("+++\nstatus = " + strconv.Quote(strings.Join(names, " | ")) + "\n")
	if isWriter(role) {
		b.WriteString("files_changed = [\"\"]\ntests = \"\"\nconcerns = []\n")
	} else {
		b.WriteString("[[finding]]\nseverity = \"critical | important | minor\"\npath = \"\"\nline = 1\nsummary = \"\"\nid = \"\"\n")
	}
	b.WriteString("+++")
	return b.String()
}

// wire decodes the front matter; tests may be a string or a list of strings.
type wire struct {
	Report
	Tests any `toml:"tests"`
}

// ParseFor parses a report. name prefixes every error as "<name>:<line>: ".
// Front matter errors end with the skeleton for role and statuses.
func ParseFor(name string, src []byte, role model.Role, statuses []model.Status) (*Report, error) {
	r, err := parse(name, src)
	if err != nil {
		var fm *fmError
		if errors.As(err, &fm) {
			return nil, fmt.Errorf("%s\nexpected front matter:\n%s", fm.msg, Skeleton(role, statuses))
		}
		return nil, err
	}
	return r, nil
}

// fmError marks an error that the skeleton helps fix.
type fmError struct{ msg string }

func (e *fmError) Error() string { return e.msg }

func parse(name string, src []byte) (*Report, error) {
	lines := strings.Split(string(src), "\n")
	if trimCR(lines[0]) == "---" {
		return nil, &fmError{fmt.Sprintf("%s:1: front matter is YAML; use TOML between +++ lines", name)}
	}
	end, err := tomlpos.SplitFrontMatter(lines)
	switch {
	case errors.Is(err, tomlpos.ErrMissing):
		return nil, &fmError{fmt.Sprintf("%s:1: missing front matter (first line must be +++)", name)}
	case err != nil:
		return nil, &fmError{fmt.Sprintf("%s:1: unterminated front matter (no closing +++)", name)}
	}

	fmLines := make([]string, 0, end-1)
	for _, l := range lines[1:end] {
		fmLines = append(fmLines, trimCR(l))
	}
	fm := strings.Join(fmLines, "\n")
	var w wire
	md, err := toml.Decode(fm, &w)
	if err != nil {
		return nil, &fmError{frontMatterError(name, err).Error()}
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		k := undecoded[0]
		line := 1
		if n := tomlpos.KeyLine(lines[1:end], k[len(k)-1]); n > 0 {
			line = n + 1
		}
		return nil, fmt.Errorf("%s:%d: unknown key %s", name, line, k.String())
	}
	r := w.Report
	if r.Tests, err = joinTests(w.Tests); err != nil {
		line := 1
		if n := tomlpos.KeyLine(lines[1:end], "tests"); n > 0 {
			line = n + 1
		}
		return nil, fmt.Errorf("%s:%d: %w", name, line, err)
	}
	if r.Status == "" {
		return nil, fmt.Errorf("%s:1: missing status", name)
	}

	r.Body = strings.Join(lines[end+1:], "\n")
	return &r, nil
}

// joinTests turns a decoded tests value into one string; a list joins with "; ".
func joinTests(v any) (string, error) {
	errType := errors.New("tests must be a string or a list of strings")
	switch t := v.(type) {
	case nil:
		return "", nil
	case string:
		return t, nil
	case []any:
		parts := make([]string, len(t))
		for i, e := range t {
			s, ok := e.(string)
			if !ok {
				return "", errType
			}
			parts[i] = s
		}
		return strings.Join(parts, "; "), nil
	}
	return "", errType
}

// frontMatterError locates a decode error in the file. Front matter line 1 is
// file line 2.
func frontMatterError(name string, err error) error {
	if p, ok := tomlpos.Locate(err); ok {
		return fmt.Errorf("%s:%d: front matter: %s", name, p.Line+1, p.Msg)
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

// checkFriction requires each friction entry to be one non-empty line.
func checkFriction(r *Report) error {
	for i, e := range r.Friction {
		if strings.TrimSpace(e) == "" || strings.ContainsAny(e, "\r\n") {
			return fmt.Errorf("friction entry %d: one non-empty line", i+1)
		}
	}
	return nil
}

func validateWriter(r *Report, allowed []model.Status) error {
	if err := checkStatus(r.Status, allowed); err != nil {
		return err
	}
	if err := checkFriction(r); err != nil {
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
	if err := checkFriction(r); err != nil {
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
