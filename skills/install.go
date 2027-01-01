package skills

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/stanlrt/spindle/internal/atomicfile"
)

const (
	skillFileName  = "SKILL.md"
	managedMarker  = ".spindle-managed"
	managedContent = "managed by spindle\n"
)

// retiredSkills lists Spindle skill directories shipped by older versions that
// Install prunes on upgrade when they carry Spindle's .spindle-managed marker.
var retiredSkills = []string{"spindle", "writing-plans"}

// InstallDir returns <home>/.agents/skills, or "" when home is empty.
func InstallDir(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".agents", "skills")
}

// InstallPlan describes the bundled Spindle skills to install or update under
// ~/.agents/skills/. Call Apply to write them atomically.
type InstallPlan struct {
	Dir         string
	NeedsChange bool
	ToInstall   []string
	ToUpdate    []string
	ToRemove    []string
	Skipped     []string
	Summary     []string
	Notes       []string

	writes  []Skill
	removes []string
}

// CheckState describes the live installation state of bundled Spindle skills
// under ~/.agents/skills/ for spindle doctor.
type CheckState struct {
	Dir       string
	Installed []string
	Missing   []string
	Outdated  []string
	Retired   []string
	Foreign   []string
	Detail    string
	OK        bool
}

type skillSlotStatus int

const (
	slotMissing skillSlotStatus = iota
	slotCurrent
	slotOutdated
	slotForeign
)

// inspectSkillSlot uses Lstat on skillDir and skillPath so symlinks (including
// dangling symlinks) and non-directory files are never followed, overwritten,
// or treated as fatal ENOTDIR errors.
func inspectSkillSlot(dir string, sk Skill) (status skillSlotStatus, note string, err error) {
	skillDir := filepath.Join(dir, sk.Name)
	skillPath := filepath.Join(skillDir, skillFileName)

	dirInfo, derr := os.Lstat(skillDir)
	switch {
	case errors.Is(derr, fs.ErrNotExist):
		return slotMissing, "", nil
	case derr != nil:
		return 0, "", fmt.Errorf("skills: stat %s: %w", skillDir, derr)
	case dirInfo.Mode()&os.ModeSymlink != 0:
		return slotForeign, fmt.Sprintf("skill %s at %s is a symlink and is not managed by spindle; left as is", sk.Name, skillDir), nil
	case !dirInfo.IsDir():
		return slotForeign, fmt.Sprintf("skill %s at %s is not a directory and is not managed by spindle; left as is", sk.Name, skillDir), nil
	}

	fileInfo, ferr := os.Lstat(skillPath)
	switch {
	case errors.Is(ferr, fs.ErrNotExist):
		return slotMissing, "", nil
	case ferr != nil:
		return 0, "", fmt.Errorf("skills: stat %s: %w", skillPath, ferr)
	case fileInfo.Mode()&os.ModeSymlink != 0:
		return slotForeign, fmt.Sprintf("skill %s at %s is a symlink and is not managed by spindle; left as is", sk.Name, skillPath), nil
	case !fileInfo.Mode().IsRegular():
		return slotForeign, fmt.Sprintf("skill %s at %s is not a regular file and is not managed by spindle; left as is", sk.Name, skillPath), nil
	}

	existing, rerr := os.ReadFile(skillPath)
	if rerr != nil {
		return 0, "", fmt.Errorf("skills: read %s: %w", skillPath, rerr)
	}
	if bytes.Equal(existing, sk.Content) {
		return slotCurrent, "", nil
	}

	markerPath := filepath.Join(skillDir, managedMarker)
	markerInfo, merr := os.Lstat(markerPath)
	switch {
	case merr == nil && markerInfo.Mode().IsRegular():
		return slotOutdated, "", nil
	case errors.Is(merr, fs.ErrNotExist) || merr == nil:
		return slotForeign, fmt.Sprintf("skill %s at %s differs and is not managed by spindle; left as is", sk.Name, skillPath), nil
	default:
		return 0, "", fmt.Errorf("skills: stat %s: %w", markerPath, merr)
	}
}

// isManagedRetiredSkill reports whether <dir>/<name> is a real directory (not
// a symlink) that contains a regular .spindle-managed marker file. Unmanaged
// user-authored directories, symlinks, and non-directories always return false.
func isManagedRetiredSkill(dir, name string) (bool, error) {
	skillDir := filepath.Join(dir, name)
	dirInfo, derr := os.Lstat(skillDir)
	switch {
	case errors.Is(derr, fs.ErrNotExist):
		return false, nil
	case derr != nil:
		return false, fmt.Errorf("skills: stat %s: %w", skillDir, derr)
	case dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir():
		return false, nil
	}
	markerPath := filepath.Join(skillDir, managedMarker)
	markerInfo, merr := os.Lstat(markerPath)
	switch {
	case merr == nil && markerInfo.Mode().IsRegular():
		return true, nil
	case errors.Is(merr, fs.ErrNotExist) || merr == nil:
		return false, nil
	default:
		return false, fmt.Errorf("skills: stat %s: %w", markerPath, merr)
	}
}

// PlanInstall inspects <home>/.agents/skills/ without modifying disk and returns
// the exact set of bundled Spindle skills to install, update, or prune. Existing
// skills that are symlinks, non-directories, or have different content without
// Spindle's .spindle-managed marker are never overwritten or deleted.
func PlanInstall(home string) (*InstallPlan, error) {
	dir := InstallDir(home)
	if dir == "" {
		return &InstallPlan{}, nil
	}
	plan := &InstallPlan{Dir: dir}
	for _, sk := range All() {
		status, note, err := inspectSkillSlot(dir, sk)
		if err != nil {
			return nil, err
		}
		switch status {
		case slotMissing:
			plan.ToInstall = append(plan.ToInstall, sk.Name)
			plan.writes = append(plan.writes, sk)
			plan.NeedsChange = true
		case slotCurrent:
			// Already matches bundled version.
		case slotOutdated:
			plan.ToUpdate = append(plan.ToUpdate, sk.Name)
			plan.writes = append(plan.writes, sk)
			plan.NeedsChange = true
		case slotForeign:
			plan.Skipped = append(plan.Skipped, sk.Name)
			plan.Notes = append(plan.Notes, note)
		}
	}
	for _, name := range retiredSkills {
		managed, err := isManagedRetiredSkill(dir, name)
		if err != nil {
			return nil, err
		}
		if managed {
			plan.ToRemove = append(plan.ToRemove, name)
			plan.removes = append(plan.removes, name)
			plan.NeedsChange = true
		}
	}
	if len(plan.ToInstall) > 0 {
		plan.Summary = append(plan.Summary, fmt.Sprintf("install %d spindle skill(s) in %s (%s)", len(plan.ToInstall), dir, strings.Join(plan.ToInstall, ", ")))
	}
	if len(plan.ToUpdate) > 0 {
		plan.Summary = append(plan.Summary, fmt.Sprintf("update %d spindle skill(s) in %s (%s)", len(plan.ToUpdate), dir, strings.Join(plan.ToUpdate, ", ")))
	}
	if len(plan.ToRemove) > 0 {
		plan.Summary = append(plan.Summary, fmt.Sprintf("remove %d retired spindle skill(s) in %s (%s)", len(plan.ToRemove), dir, strings.Join(plan.ToRemove, ", ")))
	}
	return plan, nil
}

// Apply writes every planned skill and its .spindle-managed marker atomically,
// and prunes retired managed skill directories.
func (p *InstallPlan) Apply() error {
	if p == nil || !p.NeedsChange || (len(p.writes) == 0 && len(p.removes) == 0) {
		return nil
	}
	for _, sk := range p.writes {
		status, _, err := inspectSkillSlot(p.Dir, sk)
		if err != nil {
			return err
		}
		if status == slotForeign || status == slotCurrent {
			continue
		}
		skillDir := filepath.Join(p.Dir, sk.Name)
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			return fmt.Errorf("skills: create %s: %w", skillDir, err)
		}
		if err := atomicfile.Write(skillDir, skillFileName, sk.Content, 0o644); err != nil {
			return fmt.Errorf("skills: write %s: %w", sk.Name, err)
		}
		if err := atomicfile.Write(skillDir, managedMarker, []byte(managedContent), 0o644); err != nil {
			return fmt.Errorf("skills: write marker for %s: %w", sk.Name, err)
		}
	}
	for _, name := range p.removes {
		managed, err := isManagedRetiredSkill(p.Dir, name)
		if err != nil {
			return err
		}
		if !managed {
			continue
		}
		skillDir := filepath.Join(p.Dir, name)
		if err := os.RemoveAll(skillDir); err != nil {
			return fmt.Errorf("skills: remove retired skill %s: %w", name, err)
		}
	}
	return nil
}

// Install plans and applies Spindle skill installation in one step.
func Install(home string) (*InstallPlan, error) {
	plan, err := PlanInstall(home)
	if err != nil {
		return nil, err
	}
	if err := plan.Apply(); err != nil {
		return nil, err
	}
	return plan, nil
}

// Check inspects <home>/.agents/skills/ without modifying disk.
func Check(home string) CheckState {
	dir := InstallDir(home)
	if dir == "" {
		return CheckState{}
	}
	st := CheckState{Dir: dir}
	for _, sk := range All() {
		status, _, err := inspectSkillSlot(dir, sk)
		if err != nil {
			st.Detail = err.Error()
			return st
		}
		switch status {
		case slotMissing:
			st.Missing = append(st.Missing, sk.Name)
		case slotCurrent:
			st.Installed = append(st.Installed, sk.Name)
		case slotOutdated:
			st.Outdated = append(st.Outdated, sk.Name)
		case slotForeign:
			st.Foreign = append(st.Foreign, sk.Name)
		}
	}
	for _, name := range retiredSkills {
		managed, err := isManagedRetiredSkill(dir, name)
		if err != nil {
			st.Detail = err.Error()
			return st
		}
		if managed {
			st.Retired = append(st.Retired, name)
		}
	}
	st.OK = len(st.Missing) == 0 && len(st.Outdated) == 0 && len(st.Retired) == 0 && len(st.Foreign) == 0
	return st
}
