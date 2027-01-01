package skills

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

var (
	limits = map[string]int{"using-spindle": 250}
)

const defaultLimit = 500

func TestSkills(t *testing.T) {
	dirs, err := filepath.Glob("*/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range dirs {
		name := filepath.Dir(path)
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			text := string(b)
			parts := strings.SplitN(text, "---\n", 3)
			if len(parts) != 3 || parts[0] != "" {
				t.Fatal("no front matter between --- lines")
			}
			fm, body := parts[1], parts[2]
			if !strings.Contains(fm, "name: "+name+"\n") {
				t.Errorf("front matter name is not %q", name)
			}
			if !strings.Contains(fm, "description: Use when ") {
				t.Error(`description must start with "Use when "`)
			}
			limit := defaultLimit
			if l, ok := limits[name]; ok {
				limit = l
			}
			if n := len(strings.Fields(body)); n > limit {
				t.Errorf("%d words, limit %d", n, limit)
			}
			if testutil.ArgDigit.MatchString(text) {
				t.Error("contains $<digit> (harnesses substitute skill arguments)")
			}
			if m := testutil.BannedNames.FindString(text); m != "" {
				t.Errorf("names a product or harness: %q", m)
			}
		})
	}
}

func TestBrainstormingRules(t *testing.T) {
	b, err := os.ReadFile("brainstorming/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{"[plugins]", "spindle ask", "builder-check", "## Decisions"} {
		if !strings.Contains(text, want) {
			t.Errorf("brainstorming skill does not name %q", want)
		}
	}
	if strings.Contains(text, "docs/specs/2026-12-13-spindle-design.md") {
		t.Errorf("brainstorming skill references repo-internal design spec path")
	}
}

// TestWritingTasksExample keeps the example in the skill valid.
func TestWritingTasksExample(t *testing.T) {
	b, err := os.ReadFile("writing-tasks/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	block := func(lang string) []byte {
		found := regexp.MustCompile("(?ms)^```"+lang+"\n(.*?)^```$").FindAllSubmatch(b, -1)
		if len(found) != 1 {
			t.Fatalf("%d %s blocks, want 1", len(found), lang)
		}
		return found[0][1]
	}
	const id = "export-csv"
	if !strings.Contains(string(b), "Example, `"+id+"`:") {
		t.Errorf("the example is not named %q", id)
	}
	g := task.NewGraph([]task.Folder{
		{Dir: ".spindle/drafts/" + id, TOML: block("toml"), HasSpec: true, Spec: block("markdown")},
		{Dir: "docs/spindle/tasks/report-model", TOML: []byte(`title = "Report model"`)},
	}, nil)
	for _, p := range g.Problems(id) {
		t.Error(p)
	}
	if got, ok := g.Task(id); !ok || got.Stub || len(got.Needs) == 0 {
		t.Errorf("the example is %+v, want a task with a spec and a need", got)
	}
}

// TestWritingTasksIsReachable verifies that the writing-tasks skill is
// invocable and linked from both using-spindle and brainstorming.
func TestWritingTasksIsReachable(t *testing.T) {
	const name = "writing-tasks"
	b, err := os.ReadFile(filepath.Join(name, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"disable-model-invocation:", "user-invocable: false"} {
		if strings.Contains(string(b), key) {
			t.Errorf("%s/SKILL.md still contains %q", name, key)
		}
	}
	for _, caller := range []string{"using-spindle", "brainstorming"} {
		cb, err := os.ReadFile(filepath.Join(caller, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(cb), name) {
			t.Errorf("%s/SKILL.md does not link %s", caller, name)
		}
	}
}

// TestMetricsExample keeps the gate.toml and compared.toml examples in the
// metrics skill valid against the real gate parser and overlap validator.
func TestMetricsExample(t *testing.T) {
	b, err := os.ReadFile("metrics/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?ms)^```toml\n(.*?)^```$").FindAllSubmatch(b, -1)
	if len(blocks) != 2 {
		t.Fatalf("%d toml blocks, want 2 (gate.toml and compared.toml)", len(blocks))
	}
	const name = "core-imports"
	if !strings.Contains(string(b), "Example, `"+name+"`:") {
		t.Errorf("the example is not named %q", name)
	}
	folder := gate.Folder{
		Name: name,
		Files: []trunk.File{
			{Path: gate.Dir + "/" + name + "/gate.toml", Data: blocks[0][1]},
			{Path: gate.Dir + "/" + name + "/compared.toml", Data: blocks[1][1]},
			{Path: gate.Dir + "/" + name + "/plants/bad-import.patch", Data: []byte("diff --git a/src/a b/src/a\n")},
		},
	}
	existing := []gate.Gate{{
		Name:   "public-exports",
		Rule:   "Every exported symbol is listed in the manifest",
		Inputs: []string{"src/**"},
		Blocks: gate.Yes,
	}}
	g, overlaps, problems := gate.ValidateAdd(folder, existing)
	for _, p := range problems {
		t.Error(p)
	}
	if g.Name != name || g.Blocks != gate.Proposed || len(overlaps) != 1 {
		t.Errorf("validated example = (%+v, %d overlaps), want %q proposed with 1 overlap", g, len(overlaps), name)
	}
	compared, cmpProblems := gate.Comparisons(folder, overlaps)
	for _, p := range cmpProblems {
		t.Error(p)
	}
	if len(compared) != 1 || compared[0].Verdict != gate.Compatible {
		t.Errorf("compared = %+v, want 1 compatible verdict", compared)
	}
	text := string(b)
	for _, want := range []string{
		"spindle gate add",
		"spindle gate run",
		"spindle gate prove",
		"spindle gate approve",
		"spindle task approve gate/",
		"spindle gate withdraw",
		"compared.toml",
		"plants/",
		".spindle.toml",
		"[gates]",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("metrics/SKILL.md does not mention %q", want)
		}
	}
}

// TestMetricsIsReachable verifies that the metrics skill is invocable and
// linked from using-spindle, writing-tasks, and brainstorming.
func TestMetricsIsReachable(t *testing.T) {
	const name = "metrics"
	b, err := os.ReadFile(filepath.Join(name, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"disable-model-invocation:", "user-invocable: false"} {
		if strings.Contains(string(b), key) {
			t.Errorf("%s/SKILL.md still contains %q", name, key)
		}
	}
	for _, caller := range []string{"using-spindle", "writing-tasks", "brainstorming"} {
		cb, err := os.ReadFile(filepath.Join(caller, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(cb), name) {
			t.Errorf("%s/SKILL.md does not link %s", caller, name)
		}
	}
}

func TestSetupSpindleSkill(t *testing.T) {
	const name = "setup-spindle"
	b, err := os.ReadFile(filepath.Join(name, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, key := range []string{"disable-model-invocation:", "user-invocable: false"} {
		if strings.Contains(text, key) {
			t.Errorf("%s/SKILL.md contains %q", name, key)
		}
	}
	for _, want := range []string{
		"spindle init",
		"spindle doctor",
		"[gates]",
		"edited",
		"affected",
		"full",
		"[capabilities]",
		"browser",
		"[plugins]",
		"[types.*]",
		"login",
		"payments",
		"migrations",
		"gates",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%s/SKILL.md does not mention %q", name, want)
		}
	}
	cb, err := os.ReadFile(filepath.Join("using-spindle", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cb), name) {
		t.Errorf("using-spindle/SKILL.md does not link %s", name)
	}
}

func TestUsingSpindleEmbedded(t *testing.T) {
	got := UsingSpindle()
	if got == "" {
		t.Fatal("UsingSpindle() returned empty string")
	}
	if strings.HasPrefix(got, "---") {
		t.Errorf("UsingSpindle() still has leading front matter delimiter:\n%s", got)
	}
	if strings.Contains(got, "name: using-spindle") {
		t.Errorf("UsingSpindle() still contains front matter metadata:\n%s", got)
	}
	if !strings.HasPrefix(got, "# Using spindle") {
		t.Errorf("UsingSpindle() does not start with heading:\n%s", got)
	}

	// Edge cases for stripFrontMatter.
	for _, tc := range []struct {
		name, in, want string
	}{
		{"crlf front matter", "---\r\nname: demo\r\n---\r\n\r\n# Body\r\n", "# Body"},
		{"no front matter", "\n# Just body\n", "# Just body"},
		{"horizontal rule in body", "---\nname: demo\n---\n\n# Body\n\n---\n\nMore\n", "# Body\n\n---\n\nMore"},
	} {
		if stripped := stripFrontMatter(tc.in); stripped != tc.want {
			t.Errorf("%s: stripFrontMatter = %q, want %q", tc.name, stripped, tc.want)
		}
	}
}

func TestAllSkillsEmbedded(t *testing.T) {
	paths, err := filepath.Glob("*/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	got := All()
	if len(got) != len(paths) {
		t.Fatalf("All() returned %d skills, want %d on disk", len(got), len(paths))
	}
	byName := make(map[string][]byte, len(got))
	for i, sk := range got {
		if i > 0 && got[i-1].Name >= sk.Name {
			t.Errorf("All() not strictly sorted: %q before %q", got[i-1].Name, sk.Name)
		}
		byName[sk.Name] = sk.Content
	}
	for _, p := range paths {
		name := filepath.Dir(p)
		want, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		content, ok := byName[name]
		if !ok {
			t.Errorf("All() missing skill %q", name)
			continue
		}
		if string(content) != string(want) {
			t.Errorf("All()[%q] bytes differ from %s", name, p)
		}
	}
}

func TestInstallSkillsSymlinkAndNonDirSafety(t *testing.T) {
	home := t.TempDir()
	skillsDir := InstallDir(home)
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Regular file at skillDir ("spindle") must be treated as Foreign/Skipped without ENOTDIR.
	nonDirPath := filepath.Join(skillsDir, "spindle")
	if err := os.WriteFile(nonDirPath, []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wantForeign := []string{"spindle"}

	if runtime.GOOS != "windows" {
		// 2. Symlinked skillDir ("brainstorming" -> external dir) must never be written through.
		extDir := t.TempDir()
		extSkill := filepath.Join(extDir, "SKILL.md")
		if err := os.WriteFile(extSkill, []byte("external skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(extDir, filepath.Join(skillsDir, "brainstorming")); err != nil {
			t.Fatal(err)
		}

		// 3. Dangling SKILL.md symlink ("metrics/SKILL.md" -> missing target) must be preserved, not overwritten.
		metricsDir := filepath.Join(skillsDir, "metrics")
		if err := os.MkdirAll(metricsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		danglingTarget := filepath.Join(t.TempDir(), "does-not-exist.md")
		if err := os.Symlink(danglingTarget, filepath.Join(metricsDir, "SKILL.md")); err != nil {
			t.Fatal(err)
		}

		// 4. Symlink SKILL.md pointing to an existing file ("writing-plans/SKILL.md") must not be overwritten.
		wpDir := filepath.Join(skillsDir, "writing-plans")
		if err := os.MkdirAll(wpDir, 0o755); err != nil {
			t.Fatal(err)
		}
		targetFile := filepath.Join(t.TempDir(), "real-plan.md")
		if err := os.WriteFile(targetFile, []byte("user linked plan\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(targetFile, filepath.Join(wpDir, "SKILL.md")); err != nil {
			t.Fatal(err)
		}

		wantForeign = []string{"brainstorming", "metrics", "spindle", "writing-plans"}
	}

	plan, err := Install(home)
	if err != nil {
		t.Fatalf("Install failed on symlink/non-dir slots: %v", err)
	}
	for _, name := range wantForeign {
		if !slices.Contains(plan.Skipped, name) {
			t.Errorf("plan.Skipped = %v, want %q skipped", plan.Skipped, name)
		}
	}

	// Regular file at skillDir remains untouched.
	if b, err := os.ReadFile(nonDirPath); err != nil || string(b) != "not a directory\n" {
		t.Fatalf("non-dir file modified: %q err=%v", string(b), err)
	}

	if runtime.GOOS != "windows" {
		// External symlinked dir untouched and has no .spindle-managed marker.
		linkTarget, err := os.Readlink(filepath.Join(skillsDir, "brainstorming"))
		if err != nil {
			t.Fatalf("brainstorming symlink broken: %v", err)
		}
		if _, err := os.Stat(filepath.Join(linkTarget, managedMarker)); err == nil {
			t.Errorf("Install wrote .spindle-managed through symlinked skillDir")
		}
		if b, err := os.ReadFile(filepath.Join(linkTarget, "SKILL.md")); err != nil || string(b) != "external skill\n" {
			t.Errorf("Install overwrote external SKILL.md through symlink: %q err=%v", string(b), err)
		}

		// Dangling symlink still exists as a symlink and did not create its target.
		danglingPath := filepath.Join(skillsDir, "metrics", "SKILL.md")
		fi, err := os.Lstat(danglingPath)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("dangling symlink altered: info=%v err=%v", fi, err)
		}

		// Target of writing-plans symlink untouched.
		wpTarget, err := os.Readlink(filepath.Join(skillsDir, "writing-plans", "SKILL.md"))
		if err != nil {
			t.Fatalf("writing-plans symlink broken: %v", err)
		}
		if b, err := os.ReadFile(wpTarget); err != nil || string(b) != "user linked plan\n" {
			t.Errorf("Install overwrote symlinked SKILL.md target: %q err=%v", string(b), err)
		}
	}

	// Other skills were installed cleanly, and Check reports Foreign accurately.
	st := Check(home)
	if st.Detail != "" || st.OK || len(st.Missing) != 0 || len(st.Outdated) != 0 {
		t.Fatalf("Check = %+v, want only Foreign entries and no missing/outdated/detail", st)
	}
	if !slices.Equal(st.Foreign, wantForeign) {
		t.Fatalf("Check.Foreign = %v, want %v", st.Foreign, wantForeign)
	}
	if len(st.Installed) != len(All())-len(wantForeign) {
		t.Fatalf("Check.Installed = %v, want %d skills installed", st.Installed, len(All())-len(wantForeign))
	}
}
