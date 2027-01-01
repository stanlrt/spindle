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
	for _, want := range []string{"[plugins]", "builder-check", "## Decisions", "writing-tasks"} {
		if !strings.Contains(text, want) {
			t.Errorf("brainstorming skill does not name %q", want)
		}
	}
	if strings.Contains(text, "docs/specs/2026-12-13-spindle-design.md") {
		t.Errorf("brainstorming skill references repo-internal design spec path")
	}
}

func TestNoShippedSkillMentionsV1Commands(t *testing.T) {
	banned := []string{"writing-plans", "spindle start", "spindle next", "spindle new", "spindle ask"}
	all := All()
	for _, retired := range []string{"writing-plans", "spindle"} {
		for _, sk := range all {
			if sk.Name == retired {
				t.Errorf("retired skill %q is still embedded in All()", retired)
			}
		}
	}
	for _, sk := range all {
		text := string(sk.Content)
		for _, needle := range banned {
			if strings.Contains(text, needle) {
				t.Errorf("skill %q mentions retired V1 command %q", sk.Name, needle)
			}
		}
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

	// 1. Regular file at skillDir ("setup-spindle") must be treated as Foreign/Skipped without ENOTDIR.
	nonDirPath := filepath.Join(skillsDir, "setup-spindle")
	if err := os.WriteFile(nonDirPath, []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wantForeign := []string{"setup-spindle"}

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

		// 4. Symlink SKILL.md pointing to an existing file ("writing-tasks/SKILL.md") must not be overwritten.
		wtDir := filepath.Join(skillsDir, "writing-tasks")
		if err := os.MkdirAll(wtDir, 0o755); err != nil {
			t.Fatal(err)
		}
		targetFile := filepath.Join(t.TempDir(), "real-tasks.md")
		if err := os.WriteFile(targetFile, []byte("user linked tasks\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(targetFile, filepath.Join(wtDir, "SKILL.md")); err != nil {
			t.Fatal(err)
		}

		wantForeign = []string{"brainstorming", "metrics", "setup-spindle", "writing-tasks"}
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

		// Target of writing-tasks symlink untouched.
		wtTarget, err := os.Readlink(filepath.Join(skillsDir, "writing-tasks", "SKILL.md"))
		if err != nil {
			t.Fatalf("writing-tasks symlink broken: %v", err)
		}
		if b, err := os.ReadFile(wtTarget); err != nil || string(b) != "user linked tasks\n" {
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

func TestInstallPrunesRetiredManagedSkills(t *testing.T) {
	t.Run("prunes managed retired skills", func(t *testing.T) {
		home := t.TempDir()
		skillsDir := InstallDir(home)
		for _, name := range []string{"writing-plans", "spindle"} {
			dir := filepath.Join(skillsDir, name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("legacy\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, managedMarker), []byte(managedContent), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		// Check reports retired managed skills before Install prunes them.
		stBefore := Check(home)
		if stBefore.OK || !slices.Equal(stBefore.Retired, []string{"spindle", "writing-plans"}) {
			t.Fatalf("Check before Install = %+v, want OK=false and Retired=[spindle writing-plans]", stBefore)
		}

		plan, err := Install(home)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if !slices.Equal(plan.ToRemove, []string{"spindle", "writing-plans"}) {
			t.Fatalf("plan.ToRemove = %v, want [spindle writing-plans]", plan.ToRemove)
		}
		for _, name := range []string{"writing-plans", "spindle"} {
			if _, err := os.Lstat(filepath.Join(skillsDir, name)); !os.IsNotExist(err) {
				t.Errorf("retired managed skill %s still exists: %v", name, err)
			}
		}
		// Check is OK with no retired skills after Install.
		stAfter := Check(home)
		if !stAfter.OK || len(stAfter.Retired) != 0 {
			t.Fatalf("Check after Install = %+v, want OK=true and no Retired", stAfter)
		}
		// Second install has nothing left to remove or install.
		plan2, err := PlanInstall(home)
		if err != nil {
			t.Fatalf("second PlanInstall: %v", err)
		}
		if plan2.NeedsChange || len(plan2.ToRemove) != 0 {
			t.Fatalf("second PlanInstall = %+v, want no changes", plan2)
		}
	})

	t.Run("preserves unmanaged user skills with same names", func(t *testing.T) {
		home := t.TempDir()
		skillsDir := InstallDir(home)
		for _, name := range []string{"writing-plans", "spindle"} {
			dir := filepath.Join(skillsDir, name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("my custom skill\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		plan, err := Install(home)
		if err != nil {
			t.Fatalf("Install: %v", err)
		}
		if len(plan.ToRemove) != 0 {
			t.Fatalf("plan.ToRemove = %v, want empty for unmanaged skills", plan.ToRemove)
		}
		if st := Check(home); !st.OK || len(st.Retired) != 0 {
			t.Fatalf("Check with unmanaged same-name dirs = %+v, want OK=true and no Retired", st)
		}
		for _, name := range []string{"writing-plans", "spindle"} {
			b, err := os.ReadFile(filepath.Join(skillsDir, name, "SKILL.md"))
			if err != nil || string(b) != "my custom skill\n" {
				t.Errorf("unmanaged skill %s altered: %q err=%v", name, string(b), err)
			}
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("preserves symlinked retired skill directories", func(t *testing.T) {
			home := t.TempDir()
			skillsDir := InstallDir(home)
			if err := os.MkdirAll(skillsDir, 0o755); err != nil {
				t.Fatal(err)
			}
			extDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(extDir, managedMarker), []byte(managedContent), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(extDir, filepath.Join(skillsDir, "spindle")); err != nil {
				t.Fatal(err)
			}
			plan, err := Install(home)
			if err != nil {
				t.Fatalf("Install: %v", err)
			}
			if len(plan.ToRemove) != 0 {
				t.Fatalf("plan.ToRemove = %v, want empty for symlinked dir", plan.ToRemove)
			}
			if st := Check(home); !st.OK || len(st.Retired) != 0 {
				t.Fatalf("Check with symlinked retired dir = %+v, want OK=true and no Retired", st)
			}
			if _, err := os.Lstat(filepath.Join(skillsDir, "spindle")); err != nil {
				t.Errorf("symlinked dir was removed: %v", err)
			}
		})

		t.Run("preserves retired skill directory with symlinked managed marker", func(t *testing.T) {
			home := t.TempDir()
			skillsDir := InstallDir(home)
			dir := filepath.Join(skillsDir, "writing-plans")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("user skill\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			extMarker := filepath.Join(t.TempDir(), managedMarker)
			if err := os.WriteFile(extMarker, []byte(managedContent), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(extMarker, filepath.Join(dir, managedMarker)); err != nil {
				t.Fatal(err)
			}

			plan, err := Install(home)
			if err != nil {
				t.Fatalf("Install: %v", err)
			}
			if len(plan.ToRemove) != 0 {
				t.Fatalf("plan.ToRemove = %v, want empty for symlinked marker", plan.ToRemove)
			}
			if st := Check(home); !st.OK || len(st.Retired) != 0 {
				t.Fatalf("Check with symlinked marker = %+v, want OK=true and no Retired", st)
			}
			b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
			if err != nil || string(b) != "user skill\n" {
				t.Errorf("skill with symlinked marker altered or deleted: %q err=%v", string(b), err)
			}
		})
	}
}
