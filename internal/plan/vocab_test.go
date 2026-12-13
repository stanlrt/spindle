package plan

import (
	"strings"
	"testing"
)

const vocabPlan = "# Build it\n\n```spindle-run\ntype = \"build\"\nslug = \"build-it\"\n```\n\n" +
	"## Task 1: Do it\n\n```spindle-task\nid = \"1\"\nfiles = [\"a.go\"]\ntest = \"make test\"\n```\n"

func TestVocabularyFromLimits(t *testing.T) {
	p, err := Parse("vocab.md", []byte(vocabPlan))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	base := Limits{MaxDepth: 3, MaxChildren: 7, MaxLeaves: 40}
	if base != (Limits{MaxDepth: 3, MaxChildren: 7, MaxLeaves: 40}) {
		t.Fatal("Limits is not comparable with ==")
	}
	if errs := p.Validate(base); len(errs) != 0 {
		t.Fatalf("nil Vocab: unexpected problems: %v", errs)
	}

	l := base
	l.Vocab = &Vocabulary{Types: []string{"feat", "fix"}}
	want := `spindle-run: type "build" is not in [commit] types (allowed: feat, fix)`
	errs := p.Validate(l)
	if len(errs) != 1 || errs[0].Error() != want {
		t.Fatalf("Validate = %v, want [%s]", errs, want)
	}
	if pr, ok := errs[0].(*Problem); !ok || len(pr.Tasks) != 0 {
		t.Errorf("problem = %#v, want no task ids", errs[0])
	}

	l.Vocab.Types = append(l.Vocab.Types, "build")
	if errs := p.Validate(l); len(errs) != 0 {
		t.Fatalf("with build allowed: %v", errs)
	}

	l.Vocab = &Vocabulary{}
	if errs := p.Validate(l); len(errs) != 1 || !strings.Contains(errs[0].Error(), "(allowed: )") {
		t.Fatalf("empty Types: %v, want one problem", errs)
	}
}
