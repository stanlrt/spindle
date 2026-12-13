package engine

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/plan"
)

func TestSeamsSubjectTemplate(t *testing.T) {
	p := &pass{cfg: config.Defaults(), plan: &plan.Plan{Type: "feat", Slug: "demo"}}
	if got := p.subject("fix wave 2"); got != "feat: fix wave 2" {
		t.Errorf("default subject = %q", got)
	}
	p.cfg.Commit.Subject = "ABC-1 {title}"
	if got := p.subject("Add x"); got != "ABC-1 Add x" {
		t.Errorf("templated subject = %q", got)
	}
}

func TestSeamsChangeTypeFromConfig(t *testing.T) {
	e := newEnv(t)
	e.commitConfig("[commit]\ntypes = [\"build\"]\n")
	if _, _, err := NewArtifact(e.root, "build", "x", true, Options{}); err != nil {
		t.Fatalf("build type: %v", err)
	}
	_, _, err := NewArtifact(e.root, "feat", "y", true, Options{})
	want := `type "feat" is not in [commit] types (allowed: build)`
	if err == nil || err.Error() != want {
		t.Errorf("feat error = %v, want %q", err, want)
	}
}

func TestSeamsNewRejectsNonKebabType(t *testing.T) {
	e := newEnv(t)
	e.commitConfig("[commit]\ntypes = [\"build\"]\n")
	var out, errb bytes.Buffer
	if code := newMain(context.Background(), []string{"Feat", "x"}, &out, &errb); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	want := `spindle new: type "Feat" is not a kebab-case tag`
	if !strings.Contains(errb.String(), want) || strings.Contains(errb.String(), "[commit] types") {
		t.Errorf("stderr %q, want %q only", errb.String(), want)
	}
}
