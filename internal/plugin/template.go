package plugin

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/tomlread"
)

// GateTemplate is a plugin-supplied gate definition with one or more plants.
// Gate templates must remain non-blocking (blocks = "proposed") until a human
// approves them and must pass proof verification before being added.
type GateTemplate struct {
	Name     string      `json:"name"`
	GateTOML string      `json:"gate_toml"`
	Plants   []PlantFile `json:"plants"`
}

// PlantFile is one planted violation attached to a GateTemplate: either a
// unified patch (Patch) or a folder containing an executable "run" file
// (Files).
type PlantFile struct {
	Name  string            `json:"name"`
	Patch string            `json:"patch,omitempty"`
	Files []PlantFolderFile `json:"files,omitempty"`
}

// PlantFolderFile is one file inside a command-based plant folder.
type PlantFolderFile struct {
	Path string `json:"path"`
	Data string `json:"data"`
	Exec bool   `json:"exec,omitempty"`
}

// ProofResult describes the verdict of proving a GateTemplate on trunk and
// against each of its plants.
type ProofResult struct {
	Proven  bool
	Faults  []string
	Unknown []string
}

// TemplateProver verifies that a GateTemplate passes on an unmodified checkout
// and fails on every plant.
type TemplateProver interface {
	ProveTemplate(ctx context.Context, tpl GateTemplate) (ProofResult, error)
}

// TemplateProverFunc adapts a function to TemplateProver.
type TemplateProverFunc func(ctx context.Context, tpl GateTemplate) (ProofResult, error)

// ProveTemplate calls f(ctx, tpl).
func (f TemplateProverFunc) ProveTemplate(ctx context.Context, tpl GateTemplate) (ProofResult, error) {
	return f(ctx, tpl)
}

// RejectedTemplate records a gate template that failed validation or proof and
// was therefore not added.
type RejectedTemplate struct {
	Template GateTemplate
	Reason   string
}

var envVarPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidateGateTemplate validates a plugin-supplied gate template against
// Spindle's gate.toml and plant rules, enforcing that plugins cannot propose
// pre-approved blocking gates (blocks = "yes").
func ValidateGateTemplate(tpl GateTemplate) []Problem {
	nameFile := &tomlread.File{Name: "gate_template"}
	if tomlread.Blank(tpl.Name) || !namePattern.MatchString(tpl.Name) || len(tpl.Name) > maxNameLength {
		nameFile.Refuse("name", fmt.Sprintf("%q is not kebab-case with at most %d characters", tpl.Name, maxNameLength), `use a kebab-case gate name, for example "format-check"`)
	}
	checkSingleLine(nameFile, "name", tpl.Name)

	gateFile := &tomlread.File{Name: "gate.toml"}
	if tomlread.Blank(tpl.GateTOML) {
		gateFile.Refuse("gate_toml", "is missing or empty", "provide a valid gate.toml definition")
	} else if top, ok := gateFile.Open([]byte(tpl.GateTOML)); ok {
		validateGateTOML(top)
	}

	plantFile := &tomlread.File{Name: "plants"}
	validateTemplatePlants(plantFile, tpl.Plants)

	return slices.Concat(nameFile.Problems, gateFile.Problems, plantFile.Problems)
}

func validateGateTOML(top tomlread.Table) {
	laterKeys := []string{"remote", "question", "automate", "limit", "better", "ratchet"}
	knownKeys := []string{"rule", "source", "owner", "cmd", "inputs", "owns", "versions", "env", "budget", "when", "blocks"}
	top.Only(knownKeys, laterKeys...)

	rule := top.Text("rule")
	source := top.Text("source")
	owner := top.Text("owner")
	cmd := top.Text("cmd")
	inputs := top.Texts("inputs")
	owns := top.Texts("owns")
	versions := top.Text("versions")
	env := top.Texts("env")
	budget := top.Text("budget")
	when := top.Text("when")
	blocks := top.Text("blocks")
	if top.Mistyped {
		return
	}

	top.Need("rule", rule, "write the sentence that must hold")
	top.Need("source", source, "say where the rule came from")
	top.Need("owner", owner, "name whom to ask about the rule")
	for _, k := range laterKeys {
		if top.Has(k) {
			top.Refuse(k, "is not supported in gate templates", "use cmd with plants")
		}
	}
	top.Need("cmd", cmd, "write the command that checks the rule")
	if len(inputs) == 0 {
		top.Refuse("inputs", "is missing or empty", `list the globs of what the rule covers, or "**"`)
	}
	for _, g := range inputs {
		top.Glob("inputs", g, "what the rule is about and what the check reads")
	}
	for _, g := range owns {
		top.Glob("owns", g, "the files that implement the check")
	}
	if top.Has("versions") {
		top.Need("versions", versions, "write a command that prints tool versions, or remove the key")
	}
	for _, v := range env {
		if !envVarPattern.MatchString(v) {
			top.Refuse("env", fmt.Sprintf("%q is not a valid environment variable name", v), "write only the variable name")
		}
	}
	if top.Has("budget") {
		top.Duration("budget", budget)
	}
	if top.Has("when") && when != "edit" && when != "land" {
		top.Refuse("when", fmt.Sprintf("is %q", when), `write "edit" or "land"`)
	}
	if top.Has("blocks") {
		switch blocks {
		case "proposed":
		case "yes":
			top.Refuse("blocks", `plugin gate templates cannot set blocks = "yes"`, `set blocks = "proposed" so a human approves blocking checks`)
		case "no":
			top.Refuse("blocks", `plugin gate templates must use blocks = "proposed"`, `set blocks = "proposed"`)
		default:
			top.Refuse("blocks", fmt.Sprintf("is %q", blocks), `set blocks = "proposed"`)
		}
	}
}

func validateTemplatePlants(c *tomlread.File, plants []PlantFile) {
	if len(plants) == 0 {
		c.Refuse("plants", "holds no plant, so nothing shows that the gate can fail", "add at least one patch or command plant")
		return
	}
	seen := map[string]bool{}
	for i, p := range plants {
		prefix := fmt.Sprintf("plants[%d]", i)
		checkSingleLine(c, prefix+".name", p.Name)
		if tomlread.Blank(p.Name) || !namePattern.MatchString(p.Name) || len(p.Name) > maxNameLength {
			c.Refuse(prefix+".name", fmt.Sprintf("%q is not kebab-case with at most %d characters", p.Name, maxNameLength), "use a kebab-case plant name")
		} else if seen[p.Name] {
			c.Refuse(prefix+".name", fmt.Sprintf("duplicate plant name %q", p.Name), "give each plant a distinct name")
		} else {
			seen[p.Name] = true
		}

		hasPatch := p.Patch != ""
		hasFiles := len(p.Files) > 0
		if hasPatch && tomlread.Blank(p.Patch) {
			c.Refuse(prefix+".patch", "is blank", "provide a non-empty patch or omit patch")
		}
		switch {
		case hasPatch && hasFiles:
			c.Refuse(prefix, "specifies both patch and files", "provide either a patch or a command folder, not both")
		case !hasPatch && !hasFiles:
			c.Refuse(prefix, "has neither a patch nor command files", `provide either a non-empty patch or a folder with an executable "run"`)
		case hasPatch:
			checkPlainText(c, prefix+".patch", p.Patch)
		case hasFiles:
			hasRun := false
			seenFiles := map[string]int{}
			seenDirs := map[string]bool{}
			for j, f := range p.Files {
				fkey := fmt.Sprintf("%s.files[%d]", prefix, j)
				checkSingleLine(c, fkey+".path", f.Path)
				before := len(c.Problems)
				checkRelativePath(c, fkey+".path", f.Path, "the plant folder")
				if len(c.Problems) == before {
					if prev, dup := seenFiles[f.Path]; dup {
						c.Refuse(fkey+".path", fmt.Sprintf("duplicates %s.files[%d] (%q)", prefix, prev, f.Path), "list each plant file at most once")
					} else if seenDirs[f.Path] {
						c.Refuse(fkey+".path", fmt.Sprintf("%q collides with a directory of another plant file", f.Path), "use distinct file and directory paths")
					} else {
						seenFiles[f.Path] = j
					}
					for dir := path.Dir(f.Path); dir != "." && dir != "/"; dir = path.Dir(dir) {
						if _, isFile := seenFiles[dir]; isFile {
							c.Refuse(fkey+".path", fmt.Sprintf("parent directory %q collides with a plant file of the same name", dir), "use distinct file and directory paths")
						}
						seenDirs[dir] = true
					}
				}
				if f.Path == "run" && f.Exec && !tomlread.Blank(f.Data) {
					hasRun = true
				}
			}
			if !hasRun {
				c.Refuse(prefix, `has no executable "run" file with content`, `include a file with path "run", exec = true, and non-empty content`)
			}
		}
	}
}

// VerifyTemplate validates tpl and runs prover against it, refusing any
// template that fails validation or fails its proof.
func VerifyTemplate(ctx context.Context, tpl GateTemplate, prover TemplateProver) error {
	if problems := ValidateGateTemplate(tpl); len(problems) > 0 {
		msgs := make([]string, len(problems))
		for i, p := range problems {
			msgs[i] = p.Error()
		}
		return fmt.Errorf("invalid gate template %q: %s", tpl.Name, strings.Join(msgs, "; "))
	}
	if prover == nil {
		return fmt.Errorf("%w: gate template %q cannot be added without a prover", ErrUnprovenTemplate, tpl.Name)
	}
	res, err := prover.ProveTemplate(ctx, tpl)
	if err != nil {
		return fmt.Errorf("%w: proving gate template %q: %w", ErrUnprovenTemplate, tpl.Name, err)
	}
	if !res.Proven || len(res.Faults) > 0 || len(res.Unknown) > 0 {
		var details []string
		details = append(details, res.Faults...)
		details = append(details, res.Unknown...)
		if len(details) == 0 {
			details = append(details, "proof did not succeed")
		}
		return fmt.Errorf("%w: gate template %q: %s", ErrUnprovenTemplate, tpl.Name, strings.Join(details, "; "))
	}
	return nil
}

// FilterVerifiedTemplates runs VerifyTemplate over each template and returns
// only templates that pass both validation and proof. Failed templates are
// returned in rejected with their refusal reasons.
func FilterVerifiedTemplates(ctx context.Context, templates []GateTemplate, prover TemplateProver) (verified []GateTemplate, rejected []RejectedTemplate) {
	for _, tpl := range templates {
		if err := VerifyTemplate(ctx, tpl, prover); err != nil {
			rejected = append(rejected, RejectedTemplate{
				Template: tpl,
				Reason:   err.Error(),
			})
			continue
		}
		verified = append(verified, tpl)
	}
	return verified, rejected
}

// ErrUnprovenTemplate is wrapped when a template fails proof verification.
var ErrUnprovenTemplate = errors.New("gate template failed proof")
