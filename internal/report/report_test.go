package report

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/model"
)

func TestParseFileErrors(t *testing.T) {
	tests := []struct {
		file     string
		want     string
		skeleton bool // a front matter error prints the writer skeleton (F53)
	}{
		{"missing-front-matter.md", "testdata/missing-front-matter.md:1: missing front matter (first line must be +++)", true},
		{"unterminated.md", "testdata/unterminated.md:1: unterminated front matter (no closing +++)", true},
		{"unknown-key.md", "testdata/unknown-key.md:3: unknown key bogus", false},
		{"missing-status.md", "testdata/missing-status.md:1: missing status", false},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			_, err := ParseFile("testdata/" + tt.file)
			if err == nil {
				t.Fatalf("ParseFile(%s) = nil error, want %q", tt.file, tt.want)
			}
			got := err.Error()
			if !tt.skeleton {
				if got != tt.want {
					t.Errorf("error = %q, want exactly %q", got, tt.want)
				}
				return
			}
			if !strings.HasPrefix(got, tt.want+"\nexpected front matter:\n") {
				t.Errorf("error = %q, want %q followed by the skeleton", got, tt.want)
			}
		})
	}
}

func TestParseFrontMatterDecodeError(t *testing.T) {
	_, err := ParseFile("testdata/bad-toml.md")
	want := `testdata/bad-toml.md:3: front matter: expected value but found "go" instead`
	if err == nil || !strings.HasPrefix(err.Error(), want+"\nexpected front matter:\n") {
		t.Errorf("error = %v, want %q (+ skeleton)", err, want)
	}
}

func TestParseWriterReport(t *testing.T) {
	r, err := ParseFile("testdata/writer-done.md")
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if r.Status != model.StatusDone {
		t.Errorf("Status = %q, want %q", r.Status, model.StatusDone)
	}
	wantFiles := []string{"internal/report/report.go", "internal/report/report_test.go"}
	if !reflect.DeepEqual(r.FilesChanged, wantFiles) {
		t.Errorf("FilesChanged = %v, want %v", r.FilesChanged, wantFiles)
	}
	if r.Tests != "go test -count=1 ./internal/report/: ok" {
		t.Errorf("Tests = %q", r.Tests)
	}
	if len(r.Findings) != 0 {
		t.Errorf("Findings = %v, want none", r.Findings)
	}
	if r.Body != "\nImplemented the schema.\n" {
		t.Errorf("Body = %q", r.Body)
	}
	if err := Validate(r, model.RoleImplementer, []model.Status{model.StatusDone, model.StatusDoneWithConcerns}); err != nil {
		t.Errorf("Validate writer: %v", err)
	}
}

func TestParseReviewerReports(t *testing.T) {
	allowed := []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
	tests := []struct {
		file    string
		status  model.Status
		sev     Severity
		hasSev  bool
		findNum int
	}{
		{"reviewer-pass.md", model.StatusPass, "", false, 0},
		{"reviewer-pass-minor.md", model.StatusPassMinor, SeverityMinor, true, 1},
		{"reviewer-fail.md", model.StatusFail, SeverityCritical, true, 1},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			r, err := ParseFile("testdata/" + tt.file)
			if err != nil {
				t.Fatalf("ParseFile: %v", err)
			}
			if r.Status != tt.status {
				t.Errorf("Status = %q, want %q", r.Status, tt.status)
			}
			if len(r.Findings) != tt.findNum {
				t.Fatalf("len(Findings) = %d, want %d", len(r.Findings), tt.findNum)
			}
			if tt.hasSev && !r.Has(tt.sev) {
				t.Errorf("Has(%q) = false", tt.sev)
			}
			if err := Validate(r, model.RolePlanReviewer, allowed); err != nil {
				t.Errorf("Validate reviewer: %v", err)
			}
		})
	}
}

func TestParseFindingFields(t *testing.T) {
	r, err := ParseFile("testdata/reviewer-pass-minor.md")
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	want := Finding{Severity: SeverityMinor, Path: "internal/report/report.go", Line: intPtr(3), Summary: "typo in comment"}
	if !reflect.DeepEqual(r.Findings[0], want) {
		t.Errorf("Findings[0] = %+v, want %+v", r.Findings[0], want)
	}
}

func TestParseBodyKeepsDelimiter(t *testing.T) {
	r, err := ParseFile("testdata/body-delimiter.md")
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	want := "\nBody line.\n+++\nstill body\n"
	if r.Body != want {
		t.Errorf("Body = %q, want %q", r.Body, want)
	}
}

func TestValidateErrors(t *testing.T) {
	writerAllowed := []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext}
	reviewerAllowed := []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
	minor := Finding{Severity: SeverityMinor, Path: "a.go", Summary: "s"}
	critical := Finding{Severity: SeverityCritical, Path: "a.go", Summary: "s"}

	tests := []struct {
		name    string
		r       *Report
		role    model.Role
		allowed []model.Status
		want    string
	}{
		{
			name:    "status not allowed",
			r:       &Report{Status: model.StatusFixed},
			role:    model.RoleImplementer,
			allowed: writerAllowed,
			want:    "status fixed not allowed for this step (allowed: done, done-with-concerns, blocked-context)",
		},
		{
			name:    "writer has findings",
			r:       &Report{Status: model.StatusDone, Tests: "ok", Findings: []Finding{minor}},
			role:    model.RoleFixer,
			allowed: writerAllowed,
			want:    "writer report has findings",
		},
		{
			name:    "writer done needs tests",
			r:       &Report{Status: model.StatusDone},
			role:    model.RoleImplementer,
			allowed: writerAllowed,
			want:    "writer report needs tests",
		},
		{
			name:    "writer done-with-concerns needs tests",
			r:       &Report{Status: model.StatusDoneWithConcerns, Tests: "  "},
			role:    model.RoleImplementer,
			allowed: writerAllowed,
			want:    "writer report needs tests",
		},
		{
			name:    "reviewer has files_changed",
			r:       &Report{Status: model.StatusPass, FilesChanged: []string{"a.go"}},
			role:    model.RoleTaskReviewer,
			allowed: reviewerAllowed,
			want:    "reviewer report has files_changed",
		},
		{
			name:    "reviewer has tests",
			r:       &Report{Status: model.StatusPass, Tests: "ok"},
			role:    model.RoleFinalReviewer,
			allowed: reviewerAllowed,
			want:    "reviewer report has tests",
		},
		{
			name:    "reviewer has concerns",
			r:       &Report{Status: model.StatusPass, Concerns: []string{"x"}},
			role:    model.RoleRefactorReviewer,
			allowed: reviewerAllowed,
			want:    "reviewer report has concerns",
		},
		{
			name:    "bad severity",
			r:       &Report{Status: model.StatusFail, Findings: []Finding{{Severity: "major", Path: "a.go", Summary: "s"}}},
			role:    model.RolePlanConsultant,
			allowed: reviewerAllowed,
			want:    "finding 1: severity major is not critical|important|minor",
		},
		{
			name:    "missing path",
			r:       &Report{Status: model.StatusFail, Findings: []Finding{{Severity: SeverityCritical, Summary: "s"}}},
			role:    model.RolePlanReviewer,
			allowed: reviewerAllowed,
			want:    "finding 1: missing path",
		},
		{
			name:    "missing summary",
			r:       &Report{Status: model.StatusFail, Findings: []Finding{critical, {Severity: SeverityMinor, Path: "b.go"}}},
			role:    model.RolePlanReviewer,
			allowed: reviewerAllowed,
			want:    "finding 2: missing summary",
		},
		{
			name:    "negative line",
			r:       &Report{Status: model.StatusFail, Findings: []Finding{{Severity: SeverityCritical, Path: "a.go", Line: intPtr(-1), Summary: "s"}}},
			role:    model.RolePlanReviewer,
			allowed: reviewerAllowed,
			want:    "finding 1: line must be >= 1",
		},
		{
			name:    "zero line",
			r:       &Report{Status: model.StatusFail, Findings: []Finding{{Severity: SeverityCritical, Path: "a.go", Line: intPtr(0), Summary: "s"}}},
			role:    model.RolePlanReviewer,
			allowed: reviewerAllowed,
			want:    "finding 1: line must be >= 1",
		},
		{
			name:    "empty allowed list",
			r:       &Report{Status: model.StatusDone, Tests: "ok"},
			role:    model.RoleImplementer,
			allowed: nil,
			want:    "status done not allowed for this step (allowed: none)",
		},
		{
			name:    "no report schema for ui_vision",
			r:       &Report{Status: model.StatusDone, Tests: "ok"},
			role:    model.RoleUIVision,
			allowed: writerAllowed,
			want:    "role ui_vision has no report schema",
		},
		{
			name:    "pass with findings",
			r:       &Report{Status: model.StatusPass, Findings: []Finding{minor}},
			role:    model.RoleFinalReviewer,
			allowed: reviewerAllowed,
			want:    "status pass with findings",
		},
		{
			name:    "pass-minor without minor",
			r:       &Report{Status: model.StatusPassMinor},
			role:    model.RoleFinalReviewer,
			allowed: reviewerAllowed,
			want:    "status pass-minor needs a minor finding and no critical or important one",
		},
		{
			name:    "pass-minor with critical",
			r:       &Report{Status: model.StatusPassMinor, Findings: []Finding{minor, critical}},
			role:    model.RoleFinalReviewer,
			allowed: reviewerAllowed,
			want:    "status pass-minor needs a minor finding and no critical or important one",
		},
		{
			name:    "fail without critical or important",
			r:       &Report{Status: model.StatusFail, Findings: []Finding{minor}},
			role:    model.RoleFinalReviewer,
			allowed: reviewerAllowed,
			want:    "status fail needs a critical or important finding",
		},
		{
			name:    "no report schema for controller",
			r:       &Report{Status: model.StatusDone, Tests: "ok"},
			role:    model.RoleController,
			allowed: writerAllowed,
			want:    "role controller has no report schema",
		},
		{
			name:    "no report schema for ui_text",
			r:       &Report{Status: model.StatusDone, Tests: "ok"},
			role:    model.RoleUIText,
			allowed: writerAllowed,
			want:    "role ui_text has no report schema",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.r, tt.role, tt.allowed)
			if err == nil {
				t.Fatalf("Validate = nil, want %q", tt.want)
			}
			// Validate adds no skeleton: the error is exact.
			if got := err.Error(); got != tt.want {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
		})
	}
}

func intPtr(n int) *int { return &n }

func TestValidateWhitespaceTestsAndBlockedWriter(t *testing.T) {
	writerAllowed := []model.Status{model.StatusDone, model.StatusBlockedContext}
	if err := Validate(&Report{Status: model.StatusBlockedContext}, model.RoleFixer, writerAllowed); err != nil {
		t.Errorf("blocked writer with empty tests: %v, want nil", err)
	}
	reviewerAllowed := []model.Status{model.StatusPass}
	if err := Validate(&Report{Status: model.StatusPass, Tests: "  "}, model.RoleTaskReviewer, reviewerAllowed); err != nil {
		t.Errorf("reviewer with whitespace tests: %v, want nil", err)
	}
}

func TestParseCRLFAndTables(t *testing.T) {
	r, err := ParseFile("testdata/crlf.md")
	if err != nil {
		t.Fatalf("ParseFile(crlf.md): %v", err)
	}
	if r.Status != model.StatusPass || len(r.Findings) != 1 {
		t.Errorf("crlf.md: status %q, %d findings", r.Status, len(r.Findings))
	}
	if r.Body != "\r\nBody.\r\n" {
		t.Errorf("crlf.md Body = %q, want %q", r.Body, "\r\nBody.\r\n")
	}
	_, err = ParseFile("testdata/unknown-table.md")
	if err == nil || err.Error() != "testdata/unknown-table.md:3: unknown key extra" {
		t.Errorf("unknown-table.md error = %v", err)
	}
}

func TestParseTypeMismatch(t *testing.T) {
	_, err := ParseFile("testdata/type-mismatch.md")
	want := "testdata/type-mismatch.md:3: front matter: incompatible types: TOML value has type string; destination has type slice"
	if err == nil || !strings.HasPrefix(err.Error(), want+"\nexpected front matter:\n") {
		t.Errorf("type-mismatch.md error = %v, want %q (+ skeleton)", err, want)
	}
}

func TestCitedPathsAndHas(t *testing.T) {
	r := &Report{Findings: []Finding{
		{Severity: SeverityMinor, Path: "z.go", Summary: "a"},
		{Severity: SeverityCritical, Path: "a.go", Summary: "b"},
		{Severity: SeverityMinor, Path: "z.go", Summary: "c"},
	}}
	want := []string{"a.go", "z.go"}
	if got := r.CitedPaths(); !reflect.DeepEqual(got, want) {
		t.Errorf("CitedPaths = %v, want %v", got, want)
	}
	if !r.Has(SeverityCritical) {
		t.Error("Has(critical) = false, want true")
	}
	if r.Has(SeverityImportant) {
		t.Error("Has(important) = true, want false")
	}
}

func TestParseFindingIDAndDeclined(t *testing.T) {
	r, err := ParseFile("testdata/reviewer-declined-ok.md")
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if r.Findings[0].ID != "F-1" {
		t.Errorf("Findings[0].ID = %q, want %q", r.Findings[0].ID, "F-1")
	}
	wantDeclined := []Declined{{Path: "internal/report/report_test.go", Reason: "outside the reviewed diff"}}
	if !reflect.DeepEqual(r.Declined, wantDeclined) {
		t.Errorf("Declined = %+v, want %+v", r.Declined, wantDeclined)
	}
	if err := Validate(r, model.RolePlanReviewer, []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}); err != nil {
		t.Errorf("Validate reviewer with ids and declined: %v", err)
	}
}

func TestValidateDeclinedErrors(t *testing.T) {
	reviewerAllowed := []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
	writerAllowed := []model.Status{model.StatusDone}
	tests := []struct {
		file    string
		role    model.Role
		allowed []model.Status
		want    string
	}{
		{"declined-missing-path.md", model.RolePlanReviewer, reviewerAllowed, "declined 1: missing path"},
		{"declined-missing-reason.md", model.RolePlanReviewer, reviewerAllowed, "declined 1: missing reason"},
		{"writer-declined.md", model.RoleImplementer, writerAllowed, "writer report has declined"},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			r, err := ParseFile("testdata/" + tt.file)
			if err != nil {
				t.Fatalf("ParseFile: %v", err)
			}
			err = Validate(r, tt.role, tt.allowed)
			if err == nil || err.Error() != tt.want {
				t.Errorf("Validate error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestFrontMatterErrorFallbackHasOneTomlPrefix(t *testing.T) {
	got := frontMatterError("r.md", errors.New("toml: something odd"))
	if want := "r.md:1: front matter: something odd"; got.Error() != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSkeletonWriter(t *testing.T) {
	writerStatuses := []model.Status{model.StatusDone, model.StatusDoneWithConcerns, model.StatusBlockedContext}
	want := "+++\n" +
		"status = \"done | done-with-concerns | blocked-context\"\n" +
		"files_changed = [\"\"]\n" +
		"tests = \"\"\n" +
		"concerns = []\n" +
		"+++"
	if got := Skeleton(model.RoleImplementer, writerStatuses); got != want {
		t.Errorf("Skeleton(implementer) =\n%s\nwant\n%s", got, want)
	}
	if got := Skeleton(model.RoleFixer, writerStatuses); got != want {
		t.Errorf("Skeleton(fixer) differs from implementer:\n%s", got)
	}
}

func TestSkeletonReviewer(t *testing.T) {
	st := []model.Status{model.StatusPass, model.StatusPassMinor, model.StatusFail}
	want := "+++\n" +
		"status = \"pass | pass-minor | fail\"\n" +
		"[[finding]]\n" +
		"severity = \"critical | important | minor\"\n" +
		"path = \"\"\n" +
		"line = 1\n" +
		"summary = \"\"\n" +
		"id = \"\"\n" +
		"+++"
	if got := Skeleton(model.RoleTaskReviewer, st); got != want {
		t.Errorf("Skeleton(task reviewer) =\n%s\nwant\n%s", got, want)
	}
}

func TestSkeletonStatusEdges(t *testing.T) {
	if got := Skeleton(model.RoleImplementer, nil); !strings.Contains(got, "status = \"\"\n") {
		t.Errorf("empty statuses: %q", got)
	}
	one := Skeleton(model.RoleImplementer, []model.Status{model.StatusDone})
	if !strings.Contains(one, "status = \"done\"\n") {
		t.Errorf("one status: %q", one)
	}
}

func TestParseErrorsEndWithSkeleton(t *testing.T) {
	writerStatuses := []model.Status{model.StatusDone, model.StatusDoneWithConcerns}
	sk := Skeleton(model.RoleImplementer, writerStatuses)
	for name, src := range map[string]string{
		"missing":      "no front matter\n",
		"unterminated": "+++\nstatus = \"done\"\n",
		"decode":       "+++\nstatus = done\n+++\n",
	} {
		_, err := ParseFor("x.md", []byte(src), model.RoleImplementer, writerStatuses)
		if err == nil || !strings.HasSuffix(err.Error(), "\nexpected front matter:\n"+sk) {
			t.Errorf("%s: error = %v, want skeleton suffix", name, err)
		}
	}
	// Parse prints the writer skeleton.
	_, err := Parse("x.md", []byte("nothing\n"))
	if err == nil || !strings.Contains(err.Error(), "\nexpected front matter:\n+++\nstatus = ") ||
		!strings.Contains(err.Error(), "files_changed") {
		t.Errorf("Parse error = %v", err)
	}
	// Non-front-matter errors carry no skeleton.
	_, err = Parse("x.md", []byte("+++\nbogus = 1\nstatus = \"done\"\n+++\n"))
	if err == nil || strings.Contains(err.Error(), "expected front matter") {
		t.Errorf("unknown key error = %v", err)
	}
}

func TestParseFileForReviewerSkeleton(t *testing.T) {
	_, err := ParseFileFor("testdata/missing-front-matter.md", model.RoleTaskReviewer,
		[]model.Status{model.StatusPass, model.StatusFail})
	if err == nil || !strings.Contains(err.Error(), "[[finding]]") {
		t.Errorf("error = %v, want reviewer skeleton", err)
	}
}

func TestYAMLFrontMatterNamed(t *testing.T) {
	for _, src := range []string{"---\nstatus: done\n---\nbody\n", "---\r\nstatus: done\r\n---\r\n"} {
		_, err := Parse("r.md", []byte(src))
		want := "r.md:1: front matter is YAML; use TOML between +++ lines\nexpected front matter:\n"
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("error = %v, want prefix %q", err, want)
		}
	}
}

func TestTestsListJoined(t *testing.T) {
	r, err := Parse("r.md", []byte("+++\nstatus = \"done\"\ntests = [\"go test ./a\", \"go test ./b\"]\n+++\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Tests != "go test ./a; go test ./b" {
		t.Errorf("Tests = %q", r.Tests)
	}
	r, err = Parse("r.md", []byte("+++\r\nstatus = \"done\"\r\ntests = \"one\"\r\n+++\r\n"))
	if err != nil || r.Tests != "one" {
		t.Errorf("string tests (CRLF): %q, %v", r.Tests, err)
	}
	r, err = Parse("r.md", []byte("+++\nstatus = \"done\"\ntests = []\n+++\n"))
	if err != nil || r.Tests != "" {
		t.Errorf("empty list: %q, %v", r.Tests, err)
	}
}

func TestTestsWrongType(t *testing.T) {
	for name, src := range map[string]string{
		"int":       "+++\nstatus = \"done\"\ntests = 3\n+++\n",
		"mixedlist": "+++\nstatus = \"done\"\ntests = [\"a\", 2]\n+++\n",
		"crlf":      "+++\r\nstatus = \"done\"\r\ntests = 3\r\n+++\r\n",
	} {
		_, err := Parse("r.md", []byte(src))
		want := "r.md:3: tests must be a string or a list of strings"
		if err == nil || err.Error() != want {
			t.Errorf("%s: error = %v, want %q", name, err, want)
		}
	}
}

func TestParseDecodeErrorLineWithSkeleton(t *testing.T) {
	_, err := Parse("r.md", []byte("+++\nstatus = \"done\"\nfiles_changed = go\n+++\n"))
	if err == nil || !strings.HasPrefix(err.Error(), "r.md:3: front matter: ") {
		t.Errorf("error = %v", err)
	}
}
