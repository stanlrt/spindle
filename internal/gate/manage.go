package gate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stanlrt/spindle/internal/trunk"
)

// InvalidError reports validation problems on a gate folder.
type InvalidError struct {
	Problems []Problem
}

func (e *InvalidError) Error() string {
	var lines []string
	for _, p := range e.Problems {
		lines = append(lines, p.Error())
	}
	return strings.Join(lines, "\n")
}

// OverlapFailure reports a gate that failed when run together with overlapping
// blocking gates on a clean checkout of trunk.
type OverlapFailure struct {
	Gate   Gate
	Result Result
}

func (f OverlapFailure) String() string {
	return fmt.Sprintf("gate %s %s: %s", f.Gate.Name, f.Result.Outcome, f.Result.Why)
}

// ProofError reports why a gate could not be added or approved.
type ProofError struct {
	Gate            string
	Proof           Proof
	OverlapFailures []OverlapFailure
}

func (e *ProofError) Error() string {
	var parts []string
	for _, f := range e.Proof.Faults {
		parts = append(parts, f)
	}
	for _, u := range e.Proof.Unknown {
		parts = append(parts, u)
	}
	for _, of := range e.OverlapFailures {
		parts = append(parts, of.String())
	}
	return fmt.Sprintf("gate %s failed proof:\n  %s", e.Gate, strings.Join(parts, "\n  "))
}

// LoadFromTrunk reads and parses all gates under docs/spindle/gates/ from the
// given commit or tree.
func LoadFromTrunk(ctx context.Context, t *trunk.Trunk, commit string) ([]Gate, []Folder, []Problem, error) {
	files, err := t.Files(ctx, commit, Dir)
	if err != nil {
		return nil, nil, nil, err
	}
	folders, problems := Folders(files)
	var gates []Gate
	for _, f := range folders {
		g, gp := Parse(f)
		problems = append(problems, gp...)
		if len(gp) == 0 {
			gates = append(gates, g)
		}
	}
	return gates, folders, problems, nil
}

// LoadFromDir reads and parses all gates under <root>/docs/spindle/gates/ on
// disk (used by local `gate run` when working without a remote).
func LoadFromDir(root string) ([]Gate, []Folder, []Problem, error) {
	base := filepath.Join(root, filepath.FromSlash(Dir))
	entries, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	var files []trunk.File
	for _, e := range entries {
		full := filepath.Join(base, e.Name())
		if !e.IsDir() {
			data, err := os.ReadFile(full)
			if err != nil {
				return nil, nil, nil, err
			}
			files = append(files, trunk.File{Path: Dir + "/" + e.Name(), Data: data})
			continue
		}
		f, err := ReadFolder(full)
		if err != nil {
			return nil, nil, nil, err
		}
		files = append(files, f.Files...)
	}
	folders, problems := Folders(files)
	var gates []Gate
	for _, f := range folders {
		g, gp := Parse(f)
		problems = append(problems, gp...)
		if len(gp) == 0 {
			gates = append(gates, g)
		}
	}
	return gates, folders, problems, nil
}

// ReadFolder reads a gate folder from disk. The folder's base name is the gate
// name.
func ReadFolder(dir string) (Folder, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Folder{}, err
	}
	f := Folder{Name: filepath.Base(dir)}
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != dir && strings.EqualFold(e.Name(), ".git") {
			return fmt.Errorf("%s: git stores no path with the name .git", p)
		}
		if p == dir {
			if !e.IsDir() {
				return fmt.Errorf("%s is not a folder", dir)
			}
			return nil
		}
		if e.IsDir() {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file; put a copy of the file there", p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		f.Files = append(f.Files, trunk.File{
			Path: f.path(filepath.ToSlash(rel)),
			Data: data,
			Exec: info.Mode()&0o100 != 0,
		})
		return nil
	})
	return f, err
}

// activeGates filters out withdrawn (Blocks == No) gates.
func activeGates(gates []Gate) []Gate {
	var out []Gate
	for _, g := range gates {
		if g.Blocks != No {
			out = append(out, g)
		}
	}
	return out
}

// ValidateAdd validates a gate folder being added against existing gates on
// trunk. New gates must start with blocks = "proposed", cannot overwrite an
// existing blocking gate, and must include compared.toml verdicts for all
// overlapping active gates.
func ValidateAdd(f Folder, existing []Gate) (Gate, []Overlap, []Problem) {
	g, problems := Parse(f)
	if g.Blocks != Proposed {
		problems = append(problems, Problem{
			File: f.path("gate.toml"),
			Key:  "blocks",
			Rule: fmt.Sprintf(`new gate has blocks = %q, but every new gate must start as "proposed"`, g.Blocks),
			Fix:  `set blocks = "proposed" (or omit blocks) and approve it later with spindle gate approve ` + f.Name,
		})
	}
	for _, ex := range existing {
		if ex.Name == g.Name && ex.Blocks == Yes {
			problems = append(problems, Problem{
				File: f.path("gate.toml"),
				Key:  "name",
				Rule: fmt.Sprintf("%q is already a blocking gate on trunk", g.Name),
				Fix:  "changes to a blocking gate must go through a reviewed task rather than gate add",
			})
		}
	}
	overlaps := Overlaps(g, activeGates(existing))
	if len(overlaps) > 0 {
		_, cmpProblems := Comparisons(f, overlaps)
		problems = append(problems, cmpProblems...)
	}
	return g, overlaps, problems
}

// ProveWithOverlaps proves g against its plants on commit and then verifies g
// together with all overlapping blocking gates on one clean checkout of commit.
func ProveWithOverlaps(ctx context.Context, p Prover, g Gate, overlaps []Overlap, commit string) (Proof, []OverlapFailure, error) {
	proof, err := p.Prove(ctx, g, commit)
	if err != nil || !proof.Proven() {
		return proof, nil, err
	}
	var blocking []Gate
	for _, o := range overlaps {
		if o.Gate.Blocks == Yes {
			blocking = append(blocking, o.Gate)
		}
	}
	if len(blocking) == 0 {
		return proof, nil, nil
	}
	var failures []OverlapFailure
	left, err := p.inCheckout(ctx, g, commit, "overlaps", func(c Checkout) error {
		toRun := append([]Gate{g}, blocking...)
		for _, check := range toRun {
			res, err := Run(ctx, p.Runner, c, check, p.log(g, "overlap-"+check.Name))
			if err != nil {
				return err
			}
			if res.Outcome != Passed {
				failures = append(failures, OverlapFailure{Gate: check, Result: res})
			}
		}
		return nil
	})
	if left != nil {
		proof.Left = append(proof.Left, left.Error())
	}
	return proof, failures, err
}

// AddResult describes a gate committed as proposed to trunk.
type AddResult struct {
	Gate     Gate
	Commit   string
	Proof    Proof
	Overlaps []Overlap
}

// Add validates a gate folder on disk, proves it on trunk (and alongside all
// overlapping blocking gates), and commits it to trunk as proposed.
func Add(ctx context.Context, p Prover, t *trunk.Trunk, dir string) (AddResult, error) {
	full, err := filepath.Abs(dir)
	if err != nil {
		return AddResult{}, err
	}
	if strings.HasSuffix(filepath.ToSlash(filepath.Dir(full))+"/", "/"+Dir+"/") {
		return AddResult{}, fmt.Errorf("%s lies where git puts the gates of trunk, and the next git pull would fail; move it to .spindle/drafts/%s", dir, filepath.Base(full))
	}
	folder, err := ReadFolder(full)
	if err != nil {
		return AddResult{}, err
	}
	var out AddResult
	commit, err := t.Commit(ctx, func(s trunk.State) (trunk.Change, error) {
		existing, _, _, err := LoadFromTrunk(ctx, t, s.Commit)
		if err != nil {
			return trunk.Change{}, err
		}
		g, overlaps, problems := ValidateAdd(folder, existing)
		if len(problems) > 0 {
			return trunk.Change{}, &InvalidError{Problems: problems}
		}
		proof, overlapFailures, err := ProveWithOverlaps(ctx, p, g, overlaps, s.Commit)
		if err != nil {
			return trunk.Change{}, err
		}
		if !proof.Proven() || len(overlapFailures) > 0 {
			return trunk.Change{}, &ProofError{Gate: g.Name, Proof: proof, OverlapFailures: overlapFailures}
		}
		out = AddResult{Gate: g, Proof: proof, Overlaps: overlaps}
		return trunk.Change{
			Message: "chore(spindle): add gate " + g.Name,
			Remove:  []string{Dir + "/" + g.Name},
			Put:     folder.Files,
		}, nil
	})
	if err != nil {
		return AddResult{}, err
	}
	out.Commit = commit
	return out, nil
}

// ApprovalRefusal reports why a gate cannot be approved in its current state.
type ApprovalRefusal struct {
	Gate  string
	State Blocks
	Why   string
	Valid []string
}

func (r *ApprovalRefusal) Error() string {
	return fmt.Sprintf("refused: gate %s is %s; %s\nvalid now:\n  %s",
		r.Gate, r.State, r.Why, strings.Join(r.Valid, "\n  "))
}

// ApproveResult describes a gate promoted to blocks = "yes" on trunk.
type ApproveResult struct {
	Gate     Gate
	Commit   string
	Proof    Proof
	Overlaps []Overlap
	Compared []Compared
}

// Approve promotes a proposed gate on trunk to blocks = "yes" after
// re-validating compared.toml verdicts, re-proving the gate on current trunk,
// and verifying it passes alongside every overlapping blocking gate.
func Approve(ctx context.Context, p Prover, t *trunk.Trunk, name string) (ApproveResult, error) {
	return ApproveAt(ctx, p, t, name, "")
}

// ApproveAt is like Approve, and when expectedBase is non-empty also refuses if
// trunk changed any file matching the gate's inputs since expectedBase.
func ApproveAt(ctx context.Context, p Prover, t *trunk.Trunk, name, expectedBase string) (ApproveResult, error) {
	if !namePattern.MatchString(name) || len(name) > maxName {
		return ApproveResult{}, &ApprovalRefusal{
			Gate:  name,
			State: "unknown",
			Why:   fmt.Sprintf("%q is not a valid gate name", name),
			Valid: []string{"spindle gate run", "spindle gate add <dir>"},
		}
	}
	var out ApproveResult
	commit, err := t.Commit(ctx, func(s trunk.State) (trunk.Change, error) {
		existing, folders, _, err := LoadFromTrunk(ctx, t, s.Commit)
		if err != nil {
			return trunk.Change{}, err
		}
		idx := slices.IndexFunc(folders, func(f Folder) bool { return f.Name == name })
		if idx < 0 {
			return trunk.Change{}, &ApprovalRefusal{
				Gate:  name,
				State: "missing",
				Why:   "no gate with this name exists on trunk",
				Valid: []string{"spindle gate add <dir>", "spindle gate run"},
			}
		}
		folder := folders[idx]
		g, problems := Parse(folder)
		if len(problems) > 0 {
			return trunk.Change{}, &InvalidError{Problems: problems}
		}
		if g.Blocks == Yes {
			return trunk.Change{}, &ApprovalRefusal{
				Gate:  g.Name,
				State: g.Blocks,
				Why:   "the gate is already blocking",
				Valid: []string{"spindle gate prove " + g.Name, "spindle gate run"},
			}
		}
		if g.Blocks == No {
			return trunk.Change{}, &ApprovalRefusal{
				Gate:  g.Name,
				State: g.Blocks,
				Why:   "the gate was withdrawn",
				Valid: []string{"spindle gate add <dir>"},
			}
		}
		if expectedBase != "" && expectedBase != s.Commit {
			touched, err := inputsChangedBetween(ctx, t, expectedBase, s.Commit, g)
			if err != nil {
				return trunk.Change{}, err
			}
			if len(touched) > 0 {
				return trunk.Change{}, &ApprovalRefusal{
					Gate:  g.Name,
					State: g.Blocks,
					Why:   fmt.Sprintf("trunk moved and touched inputs (%s) since %s; review and approve again", strings.Join(touched, ", "), expectedBase),
					Valid: []string{"spindle gate prove " + g.Name, "spindle gate approve " + g.Name},
				}
			}
		}
		overlaps := Overlaps(g, activeGates(existing))
		var compared []Compared
		if len(overlaps) > 0 {
			var cmpProblems []Problem
			compared, cmpProblems = Comparisons(folder, overlaps)
			if len(cmpProblems) > 0 {
				return trunk.Change{}, &InvalidError{Problems: cmpProblems}
			}
		}
		proof, overlapFailures, err := ProveWithOverlaps(ctx, p, g, overlaps, s.Commit)
		if err != nil {
			return trunk.Change{}, err
		}
		if !proof.Proven() || len(overlapFailures) > 0 {
			return trunk.Change{}, &ProofError{Gate: g.Name, Proof: proof, OverlapFailures: overlapFailures}
		}
		rawTOML, ok := folder.file("gate.toml")
		if !ok {
			return trunk.Change{}, fmt.Errorf("gate %s has no gate.toml", g.Name)
		}
		updated := setBlocks(rawTOML, Yes)
		checkFolder := replaceGateTOML(folder, updated)
		parsed, gp := Parse(checkFolder)
		if len(gp) > 0 {
			return trunk.Change{}, &InvalidError{Problems: gp}
		}
		if parsed.Blocks != Yes {
			return trunk.Change{}, fmt.Errorf("gate %s: failed to set blocks = \"yes\"", g.Name)
		}
		out = ApproveResult{Gate: parsed, Proof: proof, Overlaps: overlaps, Compared: compared}
		return trunk.Change{
			Message: "chore(spindle): approve gate " + g.Name,
			Put:     []trunk.File{{Path: folder.path("gate.toml"), Data: updated}},
		}, nil
	})
	if err != nil {
		return ApproveResult{}, err
	}
	out.Commit = commit
	return out, nil
}

func inputsChangedBetween(ctx context.Context, t *trunk.Trunk, oldCommit, newCommit string, g Gate) ([]string, error) {
	oldEntries, err := t.Entries(ctx, oldCommit)
	if err != nil {
		return nil, err
	}
	newEntries, err := t.Entries(ctx, newCommit)
	if err != nil {
		return nil, err
	}
	oldMap := make(map[string]trunk.Entry, len(oldEntries))
	for _, e := range oldEntries {
		oldMap[e.Path] = e
	}
	newMap := make(map[string]trunk.Entry, len(newEntries))
	for _, e := range newEntries {
		newMap[e.Path] = e
	}
	var touched []string
	for p, ne := range newMap {
		if oe, ok := oldMap[p]; !ok || oe != ne {
			if g.covers(p) {
				touched = append(touched, p)
			}
		}
	}
	for p := range oldMap {
		if _, ok := newMap[p]; !ok && g.covers(p) {
			touched = append(touched, p)
		}
	}
	slices.Sort(touched)
	return touched, nil
}

// Withdraw marks a gate on trunk as blocks = "no" with the given reason and
// validates the resulting gate.toml before committing.
func Withdraw(ctx context.Context, t *trunk.Trunk, name, reason string) (string, error) {
	if !namePattern.MatchString(name) || len(name) > maxName {
		return "", &ApprovalRefusal{
			Gate:  name,
			State: "unknown",
			Why:   fmt.Sprintf("%q is not a valid gate name", name),
			Valid: []string{"spindle gate run"},
		}
	}
	if strings.TrimSpace(reason) == "" {
		return "", errors.New("a reason is required to withdraw a gate")
	}
	return t.Commit(ctx, func(s trunk.State) (trunk.Change, error) {
		_, folders, _, err := LoadFromTrunk(ctx, t, s.Commit)
		if err != nil {
			return trunk.Change{}, err
		}
		idx := slices.IndexFunc(folders, func(f Folder) bool { return f.Name == name })
		if idx < 0 {
			return trunk.Change{}, &ApprovalRefusal{
				Gate:  name,
				State: "missing",
				Why:   "no gate with this name exists on trunk",
				Valid: []string{"spindle gate run"},
			}
		}
		folder := folders[idx]
		rawTOML, ok := folder.file("gate.toml")
		if !ok {
			return trunk.Change{}, fmt.Errorf("gate %q has no gate.toml", name)
		}
		updated := setBlocks(rawTOML, No)
		parsed, gp := Parse(replaceGateTOML(folder, updated))
		if len(gp) > 0 {
			return trunk.Change{}, &InvalidError{Problems: gp}
		}
		if parsed.Blocks != No {
			return trunk.Change{}, fmt.Errorf("gate %s: failed to set blocks = \"no\"", name)
		}
		return trunk.Change{
			Message: fmt.Sprintf("chore(spindle): withdraw gate %s: %s", name, strings.TrimSpace(reason)),
			Put:     []trunk.File{{Path: folder.path("gate.toml"), Data: updated}},
		}, nil
	})
}

func replaceGateTOML(folder Folder, updated []byte) Folder {
	checkFolder := Folder{Name: folder.Name, Files: slices.Clone(folder.Files)}
	for i := range checkFolder.Files {
		if checkFolder.Files[i].Path == folder.path("gate.toml") {
			checkFolder.Files[i].Data = updated
		}
	}
	return checkFolder
}

// setBlocks updates or appends the top-level blocks key in a TOML document.
// It handles both double-quoted and single-quoted TOML strings while ignoring
// multiline string bodies ("""...""" and ”'...”') and comments.
func setBlocks(data []byte, b Blocks) []byte {
	lines := strings.Split(string(data), "\n")
	inMulti := "" // `"""` or `'''` when inside a multiline string
	inTable := false
	replaced := false

	for i, line := range lines {
		if inMulti != "" {
			inMulti = advanceMultiline(line, inMulti)
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			inTable = true
		}
		if !inTable && !replaced {
			if out, ok := replaceBlocksLine(line, b); ok {
				lines[i] = out
				replaced = true
				continue
			}
		}
		inMulti = advanceMultiline(line, "")
	}

	result := strings.Join(lines, "\n")
	if !replaced {
		if !strings.HasSuffix(result, "\n") && len(result) > 0 {
			result += "\n"
		}
		result += fmt.Sprintf("blocks = %q\n", string(b))
	}
	return []byte(result)
}

func replaceBlocksLine(line string, b Blocks) (string, bool) {
	eq := strings.IndexByte(line, '=')
	if eq < 0 {
		return "", false
	}
	lhs := line[:eq]
	if strings.TrimSpace(lhs) != "blocks" {
		return "", false
	}
	rhs := line[eq+1:]
	wsEnd := 0
	for wsEnd < len(rhs) && (rhs[wsEnd] == ' ' || rhs[wsEnd] == '\t') {
		wsEnd++
	}
	val := rhs[wsEnd:]
	if len(val) == 0 || (val[0] != '"' && val[0] != '\'') {
		return "", false
	}
	// Do not touch multiline string openings here.
	if strings.HasPrefix(val, `"""`) || strings.HasPrefix(val, `'''`) {
		return "", false
	}
	quote := val[0]
	end := -1
	for i := 1; i < len(val); i++ {
		if quote == '"' && val[i] == '\\' {
			i++
			continue
		}
		if val[i] == quote {
			end = i
			break
		}
	}
	if end < 0 {
		return "", false
	}
	tail := val[end+1:]
	return lhs + "=" + rhs[:wsEnd] + fmt.Sprintf("%q", string(b)) + tail, true
}

func advanceMultiline(line, inMulti string) string {
	for i := 0; i < len(line); {
		if inMulti != "" {
			if inMulti == `"""` && line[i] == '\\' {
				i += 2
				continue
			}
			if strings.HasPrefix(line[i:], inMulti) {
				inMulti = ""
				i += 3
				continue
			}
			i++
			continue
		}
		switch {
		case line[i] == '#':
			return ""
		case strings.HasPrefix(line[i:], `"""`):
			inMulti = `"""`
			i += 3
		case strings.HasPrefix(line[i:], `'''`):
			inMulti = `'''`
			i += 3
		case line[i] == '"':
			i++
			for i < len(line) {
				if line[i] == '\\' {
					i += 2
					continue
				}
				if line[i] == '"' {
					i++
					break
				}
				i++
			}
		case line[i] == '\'':
			i++
			for i < len(line) && line[i] != '\'' {
				i++
			}
			if i < len(line) {
				i++
			}
		default:
			i++
		}
	}
	return inMulti
}
