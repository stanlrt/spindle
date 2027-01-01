package doctor

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/skills"
)

func TestSkillsDoctorCheckAndFix(t *testing.T) {
	home := t.TempDir()

	// 1. Fresh home -> info finding naming missing skills and fix command.
	before := SkillsChecks(home)("")
	if len(before) != 1 || before[0].Warn || !before[0].Info || !strings.Contains(before[0].Text, "missing") || !strings.Contains(before[0].Text, "spindle doctor --fix skills") {
		t.Fatalf("before findings = %+v, want info listing missing skills", before)
	}

	// 2. Run --fix skills -> installs all bundled skills.
	var out bytes.Buffer
	fix := SkillsFix(home)
	if fix.Name != "skills" {
		t.Fatalf("fix.Name = %q, want skills", fix.Name)
	}
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "install ") {
		t.Fatalf("fix output = %q", out.String())
	}

	// 3. Doctor now reports ok.
	after := SkillsChecks(home)("")
	if len(after) != 1 || after[0].Warn || after[0].Info || !strings.Contains(after[0].Text, "spindle skills installed") {
		t.Fatalf("after findings = %+v, want single ok", after)
	}

	// 4. Second fix run reports already up to date.
	out.Reset()
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already up to date") {
		t.Fatalf("2nd fix output = %q", out.String())
	}

	// 5. Outdated managed skill is reported and repaired cleanly.
	managedPath := filepath.Join(skills.InstallDir(home), "using-spindle", "SKILL.md")
	if err := os.WriteFile(managedPath, []byte("outdated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outdated := SkillsChecks(home)("")
	if len(outdated) != 1 || !outdated[0].Info || !strings.Contains(outdated[0].Text, "outdated using-spindle") {
		t.Fatalf("outdated findings = %+v", outdated)
	}
	out.Reset()
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "update 1 spindle skill") {
		t.Fatalf("update fix output = %q", out.String())
	}

	// 6. Lingering retired managed skill is reported and pruned cleanly by fix.
	retiredDir := filepath.Join(skills.InstallDir(home), "writing-plans")
	if err := os.MkdirAll(retiredDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(retiredDir, "SKILL.md"), []byte("legacy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(retiredDir, ".spindle-managed"), []byte("managed by spindle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	retired := SkillsChecks(home)("")
	if len(retired) != 1 || !retired[0].Info || !strings.Contains(retired[0].Text, "retired writing-plans") || !strings.Contains(retired[0].Text, "spindle doctor --fix skills") {
		t.Fatalf("retired findings = %+v", retired)
	}
	out.Reset()
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "remove 1 retired spindle skill") {
		t.Fatalf("remove fix output = %q", out.String())
	}
	if _, err := os.Lstat(retiredDir); !os.IsNotExist(err) {
		t.Fatalf("retired skill directory still exists after fix: %v", err)
	}
	if clean := SkillsChecks(home)(""); len(clean) != 1 || clean[0].Warn || clean[0].Info {
		t.Fatalf("after pruning retired skill = %+v, want single ok", clean)
	}

	// 7. Unmanaged custom skill is reported as unmanaged and NOT clobbered by fix.
	customDir := filepath.Join(skills.InstallDir(home), "metrics")
	if err := os.Remove(filepath.Join(customDir, ".spindle-managed")); err != nil {
		t.Fatal(err)
	}
	const customBody = "# my custom metrics skill\n"
	if err := os.WriteFile(filepath.Join(customDir, "SKILL.md"), []byte(customBody), 0o644); err != nil {
		t.Fatal(err)
	}
	foreign := SkillsChecks(home)("")
	if len(foreign) != 1 || !foreign[0].Info || !strings.Contains(foreign[0].Text, "unmanaged metrics") {
		t.Fatalf("foreign findings = %+v", foreign)
	}
	out.Reset()
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(customDir, "SKILL.md"))
	if err != nil || string(got) != customBody {
		t.Fatalf("fix clobbered unmanaged skill: %q err=%v", string(got), err)
	}
	if len(skills.All()) == 0 {
		t.Fatal("expected bundled skills")
	}
}
