package mergepolicy

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/task"
)

type replies map[string]task.Reply

// saidNo answers "no" for every type of the example.
func saidNo() replies {
	return replies{"gates": task.No, "login": task.No, "migrations": task.No, "payments": task.No}
}

func with(name string, a task.Reply) replies {
	r := saidNo()
	r[name] = a
	return r
}

func without(name string) replies {
	r := saidNo()
	delete(r, name)
	return r
}

// review answers the questions about the types of p.
func review(p Policy, r replies) task.Review {
	var out task.Review
	for name, reply := range r {
		q := task.TypeQuestion(name, "")
		if i := slices.IndexFunc(p.Types, func(t Type) bool { return t.Name == name }); i >= 0 {
			q = task.TypeQuestion(name, p.Types[i].Means)
		}
		out.Answers = append(out.Answers, task.Answer{Question: q.Name, Text: q.Text, Reply: reply})
	}
	return out
}

func TestDecide(t *testing.T) {
	const (
		docs  = "\n[types.docs]\nmeans = \"Text\"\npaths = [\"docs/*.md\"]\nmerge = \"auto\"\n"
		types = "a person must approve changes of type "
	)
	auto := strings.Replace(example, "by-type", "auto", 1)
	ask := strings.Replace(example, "by-type", "ask", 1)
	gateFiles := []string{"docs/spindle/gates/size", "tools/size/*.sh", "hooks/hooks.json"}
	for _, tc := range []struct {
		name, text string
		change     Change
		replies    replies
		waits      bool
		reason     string
	}{
		{"no type", example, Change{Files: []string{"main.go"}}, saidNo(),
			false, "the change has no type that asks"},
		{"a path matches", example, Change{Files: []string{"main.go", "internal/auth/a.go"}}, saidNo(),
			true, types + `login (changes "internal/auth/a.go")`},
		{"several files match", example, Change{Files: []string{"internal/auth/a.go", "internal/auth/b.go", "internal/auth/c.go"}}, saidNo(),
			true, types + `login (changes "internal/auth/a.go" and 2 more)`},
		{"a name with a control character is quoted", example, Change{Files: []string{"internal/auth/a\x1b\n"}}, saidNo(),
			true, types + `login (changes "internal/auth/a\x1b\n")`},

		// A payment outside the declared paths, and a type without paths.
		{"the reviewer names a type with an empty list", example, Change{Files: []string{"main.go"}}, with("payments", task.Yes),
			true, types + "payments (the reviewer recognised it)"},
		{"the reviewer names a type without paths", example, Change{Files: []string{"main.go"}}, with("migrations", task.Yes),
			true, types + "migrations (the reviewer recognised it)"},
		{"the reviewer is unsure", example, Change{Files: []string{"main.go"}}, with("migrations", task.Unsure),
			true, types + "migrations (the reviewer is unsure)"},
		{"an answer is missing", example, Change{Files: []string{"main.go"}}, without("login"),
			true, types + "login (the reviewer has not answered)"},
		{"an answer is another word", example, Change{Files: []string{"main.go"}}, with("login", "No."),
			true, types + "login (the reviewer has not answered)"},
		{"a type is newer than the review", example + "[types.api]\nmeans = \"The API\"\nmerge = \"ask\"", Change{Files: []string{"main.go"}}, saidNo(),
			true, types + "api (the reviewer has not answered)"},
		{"an answer about a type that is gone", example, Change{Files: []string{"main.go"}}, with("api", task.Yes),
			false, "the change has no type that asks"},
		{"no review", "", Change{Files: []string{"main.go"}}, nil,
			true, types + "gates (the reviewer has not answered), login (the reviewer has not answered), migrations (the reviewer has not answered), payments (the reviewer has not answered)"},

		// Types that merge by themselves.
		{"an open type", example + docs, Change{Files: []string{"docs/a.md"}}, saidNo(),
			false, "every type of the change merges by itself: docs"},
		{"an open type beside one that asks", example + docs, Change{Files: []string{"docs/a.md", "ci/run"}}, saidNo(),
			true, types + `gates (changes "ci/run")`},
		{"a default type is opened", "[types.migrations]\nmerge = \"auto\"", Change{Files: []string{"main.go"}}, with("migrations", task.Yes),
			false, "every type of the change merges by itself: migrations"},

		// The files that the core knows for the type gates.
		{"the settings file", "", Change{Files: []string{File}}, saidNo(),
			true, types + `gates (changes "docs/spindle/control.toml")`},
		{"an existing gate", example, Change{Files: []string{"docs/spindle/gates/size/plants/a.patch"}, GateFiles: gateFiles}, saidNo(),
			true, types + `gates (changes "docs/spindle/gates/size/plants/a.patch")`},
		{"a file that a gate owns", example, Change{Files: []string{"tools/size/run.sh"}, GateFiles: gateFiles}, saidNo(),
			true, types + `gates (changes "tools/size/run.sh")`},
		{"hook settings", example, Change{Files: []string{"hooks/hooks.json"}, GateFiles: gateFiles}, saidNo(),
			true, types + `gates (changes "hooks/hooks.json")`},
		{"a new gate", example, Change{Files: []string{"docs/spindle/gates/size-2/gate.toml"}, GateFiles: gateFiles}, saidNo(),
			false, "the change has no type that asks"},

		// The whole policy.
		{"everything open", auto, Change{Files: []string{"internal/auth/a.go", File}}, with("payments", task.Unsure),
			false, `docs/spindle/control.toml says merge = "auto"`},
		{"everything open without a review", `merge = "auto"`, Change{Files: []string{"main.go"}}, nil,
			false, `docs/spindle/control.toml says merge = "auto"`},
		{"everything waits", ask + docs, Change{Files: []string{"docs/a.md"}}, saidNo(),
			true, `docs/spindle/control.toml says merge = "ask"`},
		{"the profile asks", auto, Change{Files: []string{"main.go"}, ProfileAsks: true}, saidNo(),
			true, `the profile of the task says merge = "ask"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := policy(t, tc.text)
			tc.change.Review = review(p, tc.replies)
			if tc.change.GateFiles == nil {
				tc.change.GateFiles = []string{}
			}
			got := p.Decide(tc.change)
			if got.Waits != tc.waits || got.Reason != tc.reason {
				t.Errorf("Decide = %v, %q\nwant %v, %q", got.Waits, got.Reason, tc.waits, tc.reason)
			}
		})
	}
}

func TestDecisionListsTheTypes(t *testing.T) {
	// The types are listed under every policy, because the log records them.
	for _, merge := range []string{"by-type", "auto", "ask"} {
		p := policy(t, strings.Replace(example, "by-type", merge, 1))
		got := p.Decide(Change{
			Files:     []string{"ci/b", "main.go", "ci/a"},
			GateFiles: []string{},
			Review:    review(p, replies{"gates": task.No, "login": task.No, "migrations": task.Unsure}),
		}).Types
		want := []Match{
			{Type: "gates", Merge: Ask, Files: []string{"ci/b", "ci/a"}}, // the "no" removes nothing
			{Type: "migrations", Merge: Ask, Answer: task.Unsure},
			{Type: "payments", Merge: Ask},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("merge = %q: types = %+v\nwant %+v", merge, got, want)
		}
	}
}

func TestQuestions(t *testing.T) {
	p := policy(t, example+"[types.docs]\nmeans = \"Text\"\npaths = [\"docs/*.md\"]\nmerge = \"auto\"")
	want := func(names ...string) (out []task.Question) {
		for _, typ := range p.Types {
			if slices.Contains(names, typ.Name) {
				out = append(out, task.TypeQuestion(typ.Name, typ.Means))
			}
		}
		return out
	}
	if got, want := p.Questions(Change{Files: []string{"internal/auth/a.go"}}), want("docs", "gates", "migrations", "payments"); !slices.Equal(got, want) {
		t.Errorf("Questions = %+v\nwant %+v", got, want)
	}
	if got, want := p.Questions(Change{Files: []string{"x", "docs/a.md"}, GateFiles: []string{"x"}}), want("login", "migrations", "payments"); !slices.Equal(got, want) {
		t.Errorf("Questions = %+v\nwant %+v", got, want)
	}
}

// The review stays, but its "no" was about another sentence.
func TestAnswerToAnOldSentenceIsMissing(t *testing.T) {
	c := Change{Files: []string{"main.go"}, GateFiles: []string{}, Review: review(policy(t, example), saidNo())}
	now := policy(t, strings.Replace(example, "Prices, charges", "Prices, discounts, charges", 1))
	if got, want := now.Decide(c), "a person must approve changes of type payments (the reviewer has not answered)"; !got.Waits || got.Reason != want {
		t.Errorf("Decide = %v, %q\nwant true, %q", got.Waits, got.Reason, want)
	}
}

// Without a list of files no path can match, so a "no" of the reviewer would
// open the change.
func TestMissingFilesWait(t *testing.T) {
	for _, merge := range []string{"by-type", "auto", "ask"} {
		p := policy(t, strings.Replace(example, "by-type", merge, 1))
		for want, c := range map[string]Change{
			"the files of the change are not known, which is a fault of spindle": {Files: []string{}, GateFiles: []string{}},
			"the files of the gates are not known, which is a fault of spindle":  {Files: []string{"hooks/hooks.json"}},
		} {
			c.Review = review(p, saidNo())
			if got := p.Decide(c); !got.Waits || got.Reason != want {
				t.Errorf("merge = %q: Decide = %v, %q\nwant true, %q", merge, got.Waits, got.Reason, want)
			}
		}
	}
}

// Read gives the zero policy beside a problem.
func TestZeroPolicyWaits(t *testing.T) {
	if got := (Policy{}).Decide(Change{Files: []string{"main.go"}, GateFiles: []string{}}); !got.Waits || got.Reason != "there is no valid merge policy" {
		t.Errorf("Decide = %+v", got)
	}
}
