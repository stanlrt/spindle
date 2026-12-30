// Package gate checks the rules of a repository. A gate is a folder with a
// rule, a command that checks it, and plants, which are changes that break the
// rule on purpose. The package reads gates, selects those that a change needs,
// runs them in clean checkouts and proves them against their plants.
//
// It knows commands, exit codes, globs and patches, and nothing of any
// language or tool. It stores nothing.
package gate

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/tomlread"
	"github.com/stanlrt/spindle/internal/trunk"
)

// Dir is the folder of all gates in a repository.
const Dir = "docs/spindle/gates"

// Problem is one broken rule and the way out of it.
type Problem = tomlread.Problem

// Folder is the folder of one gate.
type Folder struct {
	Name string
	// Files holds all files of the folder, with their paths in the repository.
	Files []trunk.File
}

// Folders sorts the files under Dir into the folders of the gates. It refuses a
// file that lies beside them, because a rule in it would never be checked. Only
// a README.md may lie there.
func Folders(files []trunk.File) ([]Folder, []Problem) {
	stray := &tomlread.File{Name: Dir}
	var out []Folder
	index := map[string]int{}
	for _, f := range files {
		rest, ok := strings.CutPrefix(f.Path, Dir+"/")
		name, _, inFolder := strings.Cut(rest, "/")
		switch {
		case f.Path == Dir:
			stray.Refuse("file", "is a file, but must be the folder of the gates", "move it to "+Dir+"/<name>/gate.toml")
			continue
		case ok && !inFolder && name != "README.md":
			folder := "<name>"
			if stem := strings.TrimSuffix(name, ".toml"); namePattern.MatchString(stem) {
				folder = stem
			}
			stray.Refuse(name, "lies in the folder of no gate, so nothing reads it", "move it to "+folder+"/gate.toml if it is a gate, or remove it")
			continue
		case !ok || !inFolder:
			continue
		}
		i, ok := index[name]
		if !ok {
			i = len(out)
			index[name] = i
			out = append(out, Folder{Name: name})
		}
		out[i].Files = append(out[i].Files, f)
	}
	return out, stray.Problems
}

func (f Folder) path(name string) string { return Dir + "/" + f.Name + "/" + name }

func (f Folder) file(name string) (data []byte, ok bool) {
	for _, file := range f.Files {
		if file.Path == f.path(name) {
			return file.Data, true
		}
	}
	return nil, false
}

// When says at which moments a gate runs.
type When string

// The moments. AtEdit includes the landing.
const (
	AtEdit    When = "edit"
	AtLanding When = "land"
)

// Blocks says whether a failure stops a change.
type Blocks string

// The values of Blocks. Only a human turns Proposed into Yes or No.
const (
	Proposed Blocks = "proposed"
	Yes      Blocks = "yes"
	No       Blocks = "no"
)

// Gate is a parsed gate folder.
type Gate struct {
	Name string
	// Rule is the sentence that must hold, Source where it came from, and
	// Owner whom to ask.
	Rule, Source, Owner string
	// Cmd is the command that checks the rule, from the root of the repository.
	Cmd string
	// Question is the text for the end reviewer, in place of Cmd.
	Question string
	// Inputs are the globs of what the rule is about and all that Cmd reads.
	Inputs []string
	// Owns are the globs of the files that implement the check.
	Owns []string
	// Versions is a command. Its output and the values of the variables in Env
	// decide with the files whether an old result still holds.
	Versions string
	Env      []string
	Budget   time.Duration
	When     When
	Blocks   Blocks
	Plants   []Plant
}

// Plant is a change that the gate must catch: a patch, or a folder whose
// executable "run" changes the checkout.
type Plant struct {
	Name  string
	Patch []byte
	// Folder is empty for a patch. The paths of its files start in the folder.
	Folder []trunk.File
}

const defaultBudget = 60 * time.Second

// maxName keeps the names of files and branches after a gate far below the
// limit of 255 bytes that file systems have.
const maxName = 60

var (
	namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	envPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Parse reads the files of one gate and checks every rule that needs no other
// gate. The gate is of use only when there is no problem.
func Parse(f Folder) (Gate, []Problem) {
	g := Gate{Name: f.Name}
	name := &tomlread.File{Name: Dir + "/" + f.Name}
	if !namePattern.MatchString(f.Name) || len(f.Name) > maxName {
		name.Refuse("name", fmt.Sprintf("%q is not kebab-case with at most %d characters", f.Name, maxName), `rename the folder, for example "core-imports"`)
	}
	file := &tomlread.File{Name: f.path("gate.toml")}
	hasQuestion := false
	if data, ok := f.file("gate.toml"); !ok {
		file.Refuse("file", "is missing", "write the rule and its command there")
	} else if top, ok := file.Open(data); ok {
		hasQuestion = top.Has("question")
		g.read(top)
	}
	plants := &tomlread.File{Name: f.path("plants")}
	g.Plants = readPlants(plants, f, hasQuestion)
	return g, slices.Concat(name.Problems, file.Problems, plants.Problems)
}

// later holds the keys of the format that this version cannot act on, with the
// way out. To ignore one would drop a rule without a word.
var later = []struct{ key, fix string }{
	{"remote", "give a cmd that waits for the other system and returns its exit code"},
	{"automate", "remove it"},
	{"limit", "let the cmd compare the number and fail"},
	{"better", "remove it"},
	{"ratchet", "let the cmd compare the number and fail"},
}

func (g *Gate) read(top tomlread.Table) {
	var notYet []string
	for _, l := range later {
		notYet = append(notYet, l.key)
	}
	top.Only([]string{"rule", "source", "owner", "cmd", "question", "inputs", "owns", "versions", "env", "budget", "when", "blocks"}, notYet...)
	g.Rule, g.Source, g.Owner, g.Cmd, g.Question = top.Text("rule"), top.Text("source"), top.Text("owner"), top.Text("cmd"), top.Text("question")
	g.Inputs, g.Owns = top.Texts("inputs"), top.Texts("owns")
	g.Versions, g.Env = top.Text("versions"), top.Texts("env")
	budget, when, blocks := top.Text("budget"), top.Text("when"), top.Text("blocks")
	if top.Mistyped {
		return
	}

	top.Need("rule", g.Rule, "write the sentence that must hold")
	top.Need("source", g.Source, "say where the rule came from, such as a decision with its date")
	top.Need("owner", g.Owner, "name whom to ask about the rule")
	for _, l := range later {
		if top.Has(l.key) {
			top.Refuse(l.key, "is not supported by this version", l.fix)
		}
	}
	switch {
	case top.Has("cmd") && top.Has("question"):
		top.Refuse("question", "cannot be set beside cmd", "keep either cmd or question, not both")
	case top.Has("question"):
		top.Need("question", g.Question, "write the question for the end reviewer")
	case !top.Has("remote"):
		top.Need("cmd", g.Cmd, "write the command that checks the rule")
	}
	if len(g.Inputs) == 0 {
		top.Refuse("inputs", "is missing or empty", `list the globs of what the rule is about and of all that the check reads, or "**" for everything`)
	}
	for _, in := range g.Inputs {
		top.Glob("inputs", in, "what the rule is about and what the check reads")
	}
	for _, own := range g.Owns {
		top.Glob("owns", own, "the files that implement the check")
	}
	if top.Has("versions") {
		top.Need("versions", g.Versions, "write a command that prints the versions of the tools, or remove the key")
	}
	for _, v := range g.Env {
		if !envPattern.MatchString(v) {
			top.Refuse("env", fmt.Sprintf("%q is not the name of a variable", v), "write only the name, without its value")
		}
	}
	g.Budget = defaultBudget
	if top.Has("budget") {
		g.Budget = top.Duration("budget", budget)
	}
	g.When = choice(top, "when", when, AtEdit, AtLanding)
	if top.Has("question") && !top.Has("blocks") {
		g.Blocks = Yes
	} else {
		g.Blocks = choice(top, "blocks", blocks, Proposed, Yes, No)
	}
}

// choice reads one of a few words. The first one is the default.
func choice[T ~string](top tomlread.Table, key, value string, words ...T) T {
	if !top.Has(key) {
		return words[0]
	}
	if !slices.Contains(words, T(value)) {
		top.Refuse(key, fmt.Sprintf("is %q", value), fmt.Sprintf("write one of %q", words))
	}
	return T(value)
}

// readPlants refuses every file that belongs to no plant. A plant with a
// mistake in its name would otherwise never be tried.
func readPlants(c *tomlread.File, f Folder, questionOnly bool) []Plant {
	var out []Plant
	names := map[string]bool{}
	folders := map[string]int{}
	for _, file := range f.Files {
		rest, ok := strings.CutPrefix(file.Path, f.path("plants")+"/")
		if !ok {
			continue
		}
		name, inner, inFolder := strings.Cut(rest, "/")
		if inFolder {
			i, known := folders[name]
			if !known {
				i = len(out)
				folders[name] = i
				out = append(out, Plant{Name: name})
			}
			// Git can store such a path, although it never writes one itself.
			if path := filepath.FromSlash(inner); !filepath.IsLocal(path) || strings.Contains(inner, `\`) {
				c.Refuse(name, fmt.Sprintf("holds the path %q, which may lead out of its folder", inner), `rename the file, without ".." and "\"`)
			}
			out[i].Folder = append(out[i].Folder, trunk.File{Path: inner, Data: file.Data, Exec: file.Exec})
			continue
		}
		stem, isPatch := strings.CutSuffix(name, ".patch")
		if !isPatch || stem == "" {
			c.Refuse(name, "is no plant", `name a patch "<name>.patch", or put an executable "run" in a folder "<name>"`)
			continue
		}
		out = append(out, Plant{Name: stem, Patch: file.Data})
	}
	for _, p := range out {
		if !namePattern.MatchString(p.Name) || len(p.Name) > maxName {
			c.Refuse(p.Name, fmt.Sprintf("is not kebab-case with at most %d characters", maxName), "rename the plant")
		}
		if names[p.Name] {
			c.Refuse(p.Name, "is the name of a patch and of a folder", "rename one of them")
		}
		names[p.Name] = true
		if len(p.Folder) > 0 && !slices.ContainsFunc(p.Folder, func(f trunk.File) bool { return f.Path == "run" && f.Exec }) {
			c.Refuse(p.Name, `has no executable "run"`, `add the command that breaks the rule as "run" and make it executable`)
		}
	}
	if len(out) == 0 && len(c.Problems) == 0 && !questionOnly {
		c.Refuse("plants", "holds no plant, so nothing shows that the gate can fail", "add a patch or a command that breaks the rule")
	}
	return out
}
