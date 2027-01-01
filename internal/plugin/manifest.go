// Package plugin loads, validates, selects, and runs declarative plugins for
// spindle. A plugin is a versioned folder with a plugin.toml manifest and
// executable commands that exchange JSON over stdin and stdout.
//
// This package is core and knows no language, package manager, test runner,
// CI vendor, or model name. Plugins may emit only pure declarative outputs
// (spec sections, review questions, gate templates with plants, skills,
// affected targets, CI snippets, and proposed DAG tasks); they cannot request
// state transitions, store writes, blocking gate approvals, or landing actions.
package plugin

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/stanlrt/spindle/internal/tomlpos"
	"github.com/stanlrt/spindle/internal/tomlread"
)

// ManifestFile is the manifest filename expected inside each plugin folder.
const ManifestFile = "plugin.toml"

// CurrentAPIVersion is the only plugin protocol API version supported by this
// release.
const CurrentAPIVersion = 1

// Problem is one validation failure and its remediation.
type Problem = tomlread.Problem

// CommandKind identifies one declarative hook command in [commands].
type CommandKind string

const (
	// CommandEnrich returns declarative spec sections, review questions, gate
	// templates, skills, CI snippets, and proposed tasks.
	CommandEnrich CommandKind = "enrich"
	// CommandAffected returns affected targets/commands for changed paths, or
	// requests a full fallback.
	CommandAffected CommandKind = "affected"
	// CommandProposeFastTiers inspects measured full-suite runtime and
	// configured fast tiers to optionally propose a DAG task.
	CommandProposeFastTiers CommandKind = "propose_fast_tiers"
	// CommandAdmit checks a draft task at `spindle task add` time and returns
	// declarative problems and warnings.
	CommandAdmit CommandKind = "admit"
)

// WorkflowStage names one Spindle workflow stage where a declared plugin skill applies.
type WorkflowStage string

const (
	StageBrainstorming WorkflowStage = "brainstorming"
	StagePlanning      WorkflowStage = "planning"
	StageBuilding      WorkflowStage = "building"
	StageReviewing     WorkflowStage = "reviewing"
)

// ValidWorkflowStage reports whether stage is one of the supported workflow stages.
func ValidWorkflowStage(stage WorkflowStage) bool {
	switch stage {
	case StageBrainstorming, StagePlanning, StageBuilding, StageReviewing:
		return true
	}
	return false
}

// DeclaredSkill declares one local skill file shipped by a plugin and the
// workflow stages during which Spindle should surface it.
type DeclaredSkill struct {
	Name        string
	Path        string
	Description string
	When        []WorkflowStage
}

// Manifest is the parsed, validated contents of plugin.toml.
type Manifest struct {
	Name        string
	Version     string
	APIVersion  int
	Description string
	Matches     []string
	Requires    []string
	Commands    Commands
	Skills      []DeclaredSkill
}

// SkillsForStage returns declared skills whose When list includes at least one
// of stages, preserving declaration order and deduplicating by skill name.
func (m Manifest) SkillsForStage(stages ...WorkflowStage) []DeclaredSkill {
	if len(m.Skills) == 0 || len(stages) == 0 {
		return nil
	}
	want := make(map[WorkflowStage]bool, len(stages))
	for _, st := range stages {
		want[st] = true
	}
	var out []DeclaredSkill
	seen := map[string]bool{}
	for _, sk := range m.Skills {
		if seen[sk.Name] {
			continue
		}
		if slices.ContainsFunc(sk.When, func(st WorkflowStage) bool { return want[st] }) {
			seen[sk.Name] = true
			out = append(out, sk)
		}
	}
	return out
}

// Commands holds optional relative executable paths within a plugin folder.
type Commands struct {
	Enrich           string
	Affected         string
	ProposeFastTiers string
	Admit            string
}

// Path returns the configured relative command path for kind, if present.
func (c Commands) Path(kind CommandKind) string {
	switch kind {
	case CommandEnrich:
		return c.Enrich
	case CommandAffected:
		return c.Affected
	case CommandProposeFastTiers:
		return c.ProposeFastTiers
	case CommandAdmit:
		return c.Admit
	}
	return ""
}

const maxNameLength = 60

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	semverPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	bareTOMLKey   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// ValidCapabilityName reports whether name is a valid non-empty kebab-case
// capability identifier of at most 60 characters.
func ValidCapabilityName(name string) bool {
	return !tomlread.Blank(name) && len(name) <= maxNameLength && namePattern.MatchString(name)
}

// ParseManifest parses and strictly validates a plugin.toml manifest.
// All validation problems are collected and returned together.
func ParseManifest(file string, data []byte) (Manifest, []Problem) {
	return ParseManifestForFolder("", file, data)
}

// ParseManifestForFolder parses plugin.toml and, when folderName is non-empty,
// requires that the declared manifest name matches the containing folder name.
func ParseManifestForFolder(folderName, file string, data []byte) (Manifest, []Problem) {
	c := &tomlread.File{Name: file}
	var values map[string]toml.Primitive
	md, err := toml.Decode(string(data), &values)
	if err != nil {
		pos, ok := tomlpos.Locate(err)
		if !ok {
			pos.Msg = err.Error()
		}
		c.RefuseAt(pos.Line, "syntax", pos.Msg, "write valid TOML")
		return Manifest{}, c.Problems
	}

	knownTop := []string{"name", "version", "api_version", "description", "matches", "requires", "commands", "skills"}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if !slices.Contains(knownTop, key) {
			c.RefuseAt(primitiveLine(&md, values[key]), formatTOMLKey("", key), "is not a known key", "remove it, or use one of "+strings.Join(knownTop, ", "))
		}
	}

	var m Manifest

	nameMistyped := false
	if raw, ok := values["name"]; ok {
		var s string
		if md.PrimitiveDecode(raw, &s) != nil {
			nameMistyped = true
			c.Mistyped = true
			c.RefuseAt(primitiveLine(&md, raw), "name", "is not a string", "write it in quotes")
		} else {
			m.Name = s
			checkSingleLine(c, "name", s)
			if !tomlread.Blank(s) && (!namePattern.MatchString(s) || len(s) > maxNameLength) {
				c.Refuse("name", fmt.Sprintf("%q is not kebab-case with at most %d characters", s, maxNameLength), `use lowercase letters, digits, and hyphens, for example "ci-design"`)
			}
		}
	}
	if !nameMistyped {
		c.Need("name", m.Name, `set name to the plugin folder's kebab-case name`)
	}
	if folderName != "" && m.Name != "" && m.Name != folderName {
		c.Refuse("name", fmt.Sprintf("%q does not match folder name %q", m.Name, folderName), fmt.Sprintf("set name = %q or rename the folder to %q", folderName, m.Name))
	}

	versionMistyped := false
	if raw, ok := values["version"]; ok {
		var s string
		if md.PrimitiveDecode(raw, &s) != nil {
			versionMistyped = true
			c.Mistyped = true
			c.RefuseAt(primitiveLine(&md, raw), "version", "is not a string", `write a semver string like "0.1.0"`)
		} else {
			m.Version = s
			checkSingleLine(c, "version", s)
			if !tomlread.Blank(s) && !semverPattern.MatchString(s) {
				c.Refuse("version", fmt.Sprintf("%q is not valid semver", s), `write a semantic version like "0.1.0"`)
			}
		}
	}
	if !versionMistyped {
		c.Need("version", m.Version, `write a semantic version like "0.1.0"`)
	}

	if raw, ok := values["api_version"]; ok {
		var v int64
		if md.PrimitiveDecode(raw, &v) != nil {
			c.Mistyped = true
			c.RefuseAt(primitiveLine(&md, raw), "api_version", "is not an integer", fmt.Sprintf("write api_version = %d", CurrentAPIVersion))
		} else if v != int64(CurrentAPIVersion) {
			c.RefuseAt(primitiveLine(&md, raw), "api_version", fmt.Sprintf("%d is not supported (want %d)", v, CurrentAPIVersion), fmt.Sprintf("set api_version = %d or update spindle", CurrentAPIVersion))
		} else {
			m.APIVersion = int(v)
		}
	} else {
		c.Refuse("api_version", "is missing", fmt.Sprintf("set api_version = %d", CurrentAPIVersion))
	}

	descMistyped := false
	if raw, ok := values["description"]; ok {
		var s string
		if md.PrimitiveDecode(raw, &s) != nil {
			descMistyped = true
			c.Mistyped = true
			c.RefuseAt(primitiveLine(&md, raw), "description", "is not a string", "write a one-line description in quotes")
		} else {
			m.Description = s
			checkSingleLine(c, "description", s)
		}
	}
	if !descMistyped {
		c.Need("description", m.Description, "write a short one-line description of the plugin")
	}

	if raw, ok := values["matches"]; ok {
		var globs []string
		if md.PrimitiveDecode(raw, &globs) != nil {
			c.Mistyped = true
			c.RefuseAt(primitiveLine(&md, raw), "matches", "is not a list of strings", `write it like ["**/*.ext"]`)
		} else {
			m.Matches = globs
			if len(globs) == 0 {
				c.Refuse("matches", "is empty", `list at least one file glob, or "**" for all files`)
			}
			for _, g := range globs {
				checkSingleLine(c, "matches", g)
				c.Glob("matches", g, "the files the plugin applies to")
			}
		}
	} else {
		c.Refuse("matches", "is missing", `list at least one file glob, or "**" for all files`)
	}

	if raw, ok := values["requires"]; ok {
		var reqs []string
		if md.PrimitiveDecode(raw, &reqs) != nil {
			c.Mistyped = true
			c.RefuseAt(primitiveLine(&md, raw), "requires", "is not a list of strings", `write it like ["browser"]`)
		} else {
			m.Requires = reqs
			seen := map[string]bool{}
			for _, capName := range reqs {
				checkSingleLine(c, "requires", capName)
				if tomlread.Blank(capName) {
					c.Refuse("requires", "cannot contain an empty capability", `use kebab-case capability names like "browser"`)
					continue
				}
				if !ValidCapabilityName(capName) {
					c.Refuse("requires", fmt.Sprintf("%q is not kebab-case with at most %d characters", capName, maxNameLength), `use lowercase letters, digits, and hyphens, for example "browser"`)
					continue
				}
				if seen[capName] {
					c.Refuse("requires", fmt.Sprintf("duplicate capability %q", capName), "remove duplicate capability entries")
					continue
				}
				seen[capName] = true
			}
		}
	}

	if raw, ok := values["commands"]; ok {
		var cmdMap map[string]toml.Primitive
		if md.PrimitiveDecode(raw, &cmdMap) != nil {
			c.Mistyped = true
			c.RefuseAt(primitiveLine(&md, raw), "commands", "is not a table", "write command paths under [commands]")
		} else {
			m.Commands = parseCommands(c, &md, cmdMap)
		}
	}

	if raw, ok := values["skills"]; ok {
		var skillMaps []map[string]toml.Primitive
		if md.PrimitiveDecode(raw, &skillMaps) != nil {
			c.Mistyped = true
			c.RefuseAt(primitiveLine(&md, raw), "skills", "is not a list of tables", "write each skill under [[skills]]")
		} else {
			m.Skills = parseDeclaredSkills(c, &md, skillMaps)
		}
	}

	return m, c.Problems
}

func parseDeclaredSkills(c *tomlread.File, md *toml.MetaData, skillMaps []map[string]toml.Primitive) []DeclaredSkill {
	known := []string{"name", "path", "description", "when"}
	seenNames := map[string]bool{}
	out := make([]DeclaredSkill, 0, len(skillMaps))

	for i, sm := range skillMaps {
		prefix := fmt.Sprintf("skills[%d]", i)
		for _, key := range slices.Sorted(maps.Keys(sm)) {
			if !slices.Contains(known, key) {
				c.RefuseAt(primitiveLine(md, sm[key]), formatTOMLKey(prefix, key), "is not a known key", "remove it, or use one of "+strings.Join(known, ", "))
			}
		}

		var sk DeclaredSkill

		nameKey := prefix + ".name"
		nameMistyped := false
		if raw, ok := sm["name"]; ok {
			var s string
			if md.PrimitiveDecode(raw, &s) != nil {
				nameMistyped = true
				c.Mistyped = true
				c.RefuseAt(primitiveLine(md, raw), nameKey, "is not a string", "write a kebab-case skill name in quotes")
			} else {
				sk.Name = s
				checkSingleLine(c, nameKey, s)
				if !tomlread.Blank(s) && (!namePattern.MatchString(s) || len(s) > maxNameLength) {
					c.RefuseAt(primitiveLine(md, raw), nameKey, fmt.Sprintf("%q is not kebab-case with at most %d characters", s, maxNameLength), `use lowercase letters, digits, and hyphens, for example "ui-brainstorming"`)
				} else if !tomlread.Blank(s) {
					if seenNames[s] {
						c.RefuseAt(primitiveLine(md, raw), nameKey, fmt.Sprintf("duplicate skill %q", s), "give each [[skills]] entry a unique name")
					}
					seenNames[s] = true
				}
			}
		}
		if !nameMistyped {
			c.Need(nameKey, sk.Name, `set name to a kebab-case skill identifier`)
		}

		pathKey := prefix + ".path"
		if raw, ok := sm["path"]; ok {
			var s string
			if md.PrimitiveDecode(raw, &s) != nil {
				c.Mistyped = true
				c.RefuseAt(primitiveLine(md, raw), pathKey, "is not a string", "write a relative path inside the plugin folder")
			} else {
				sk.Path = s
				checkSingleLine(c, pathKey, s)
				checkRelativePluginPath(c, pathKey, s)
			}
		} else {
			c.Refuse(pathKey, "is missing", "set path to a relative skill file inside the plugin folder")
		}

		descKey := prefix + ".description"
		descMistyped := false
		if raw, ok := sm["description"]; ok {
			var s string
			if md.PrimitiveDecode(raw, &s) != nil {
				descMistyped = true
				c.Mistyped = true
				c.RefuseAt(primitiveLine(md, raw), descKey, "is not a string", "write a one-line description in quotes")
			} else {
				sk.Description = s
				checkSingleLine(c, descKey, s)
			}
		}
		if !descMistyped {
			c.Need(descKey, sk.Description, "write a short one-line description of the skill")
		}

		whenKey := prefix + ".when"
		if raw, ok := sm["when"]; ok {
			var stages []string
			if md.PrimitiveDecode(raw, &stages) != nil {
				c.Mistyped = true
				c.RefuseAt(primitiveLine(md, raw), whenKey, "is not a list of strings", `write one or more of "brainstorming", "planning", "building", "reviewing"`)
			} else {
				if len(stages) == 0 {
					c.RefuseAt(primitiveLine(md, raw), whenKey, "is empty", `list at least one of "brainstorming", "planning", "building", "reviewing"`)
				}
				seenStages := map[WorkflowStage]bool{}
				for _, rawStage := range stages {
					checkSingleLine(c, whenKey, rawStage)
					st := WorkflowStage(rawStage)
					if !ValidWorkflowStage(st) {
						c.RefuseAt(primitiveLine(md, raw), whenKey, fmt.Sprintf("%q is not a valid workflow stage", rawStage), `use one of "brainstorming", "planning", "building", "reviewing"`)
						continue
					}
					if seenStages[st] {
						c.RefuseAt(primitiveLine(md, raw), whenKey, fmt.Sprintf("duplicate workflow stage %q", rawStage), "list each workflow stage at most once")
						continue
					}
					seenStages[st] = true
					sk.When = append(sk.When, st)
				}
			}
		} else {
			c.Refuse(whenKey, "is missing", `list at least one of "brainstorming", "planning", "building", "reviewing"`)
		}

		out = append(out, sk)
	}

	return out
}

func parseCommands(c *tomlread.File, md *toml.MetaData, cmdMap map[string]toml.Primitive) Commands {
	known := []string{
		string(CommandEnrich),
		string(CommandAffected),
		string(CommandProposeFastTiers),
		string(CommandAdmit),
	}
	for _, key := range slices.Sorted(maps.Keys(cmdMap)) {
		if !slices.Contains(known, key) {
			c.RefuseAt(primitiveLine(md, cmdMap[key]), formatTOMLKey("commands", key), "is not a known key", "remove it, or use one of "+strings.Join(known, ", "))
		}
	}

	readCmd := func(kind CommandKind) string {
		key := string(kind)
		raw, ok := cmdMap[key]
		if !ok {
			return ""
		}
		fullKey := formatTOMLKey("commands", key)
		var s string
		if md.PrimitiveDecode(raw, &s) != nil {
			c.Mistyped = true
			c.RefuseAt(primitiveLine(md, raw), fullKey, "is not a string", "write a relative path inside the plugin folder")
			return ""
		}
		checkSingleLine(c, fullKey, s)
		checkRelativePluginPath(c, fullKey, s)
		return s
	}

	return Commands{
		Enrich:           readCmd(CommandEnrich),
		Affected:         readCmd(CommandAffected),
		ProposeFastTiers: readCmd(CommandProposeFastTiers),
		Admit:            readCmd(CommandAdmit),
	}
}

func checkRelativePluginPath(c *tomlread.File, key, p string) {
	checkRelativePath(c, key, p, "the plugin folder")
}

func checkRelativePath(c *tomlread.File, key, p, container string) {
	if tomlread.Blank(p) {
		c.Refuse(key, "is empty", "write a relative path inside "+container+", or remove the key")
		return
	}
	if strings.TrimSpace(p) != p {
		c.Refuse(key, fmt.Sprintf("%q starts or ends with whitespace", p), fmt.Sprintf("write %q", strings.TrimSpace(p)))
		return
	}
	if strings.Contains(p, `\`) {
		c.Refuse(key, fmt.Sprintf("%q holds a backslash", p), `use "/" as the path separator`)
		return
	}
	if strings.HasPrefix(p, "/") || filepath.IsAbs(p) {
		c.Refuse(key, fmt.Sprintf("%q must be relative to %s", p, container), "write a relative path inside "+container)
		return
	}
	if strings.HasSuffix(p, "/") {
		c.Refuse(key, fmt.Sprintf("%q names a directory, not a file", p), "name the file inside "+container)
		return
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || !filepath.IsLocal(filepath.FromSlash(p)) {
		c.Refuse(key, fmt.Sprintf("%q escapes %s", p, container), `write a clean relative path without ".."`)
		return
	}
	if clean != p {
		c.Refuse(key, fmt.Sprintf("%q is not a clean relative path", p), fmt.Sprintf("write %q", clean))
	}
}

func checkSingleLine(c *tomlread.File, key, v string) {
	checkNoControl(c, key, v, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}, "write it as one line of plain text")
}

func checkPlainText(c *tomlread.File, key, v string) {
	normalized := strings.ReplaceAll(v, "\r\n", "\n")
	checkNoControl(c, key, normalized, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n'
	}, "remove control characters")
}

func checkNoControl(c *tomlread.File, key, v string, bad func(rune) bool, fix string) {
	if i := strings.IndexFunc(v, bad); i >= 0 {
		r, _ := utf8.DecodeRuneInString(v[i:])
		c.Refuse(key, fmt.Sprintf("holds the character %U, which is not allowed here", r), fix)
	}
}

func formatTOMLKey(prefix, name string) string {
	if !bareTOMLKey.MatchString(name) {
		name = strconv.Quote(name)
	}
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

type posLocator struct{}

func (*posLocator) UnmarshalTOML(any) error { return errors.New("located") }

func primitiveLine(md *toml.MetaData, raw toml.Primitive) int {
	var pe toml.ParseError
	if errors.As(md.PrimitiveDecode(raw, &posLocator{}), &pe) {
		return pe.Position.Line
	}
	return 0
}
