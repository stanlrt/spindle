package trunk

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrUnrelated means that a branch and trunk have no commit in common. Nobody
// can tell then what the branch changed: a file that trunk deleted would come
// back.
var ErrUnrelated = errors.New("the branch and trunk have no commit in common, as in a shallow clone or after a rewrite of trunk; " +
	"run git fetch --unshallow in a shallow clone, else put the work on a new branch from trunk with git cherry-pick")

// ErrMissing means that this repository does not have the commit.
var ErrMissing = errors.New("the commit is not in this repository; fetch its branch")

// Merge is the result of joining trunk with one branch. Err tells whether it
// may land.
type Merge struct {
	// Tree is the joined content. After a conflict it holds conflict markers
	// and must never land.
	Tree     string
	Conflict bool
	// ConflictFiles names the files in conflict. It may be empty after a
	// conflict between folders.
	ConflictFiles []string
	// Changed lists the files that the branch changes on trunk, those in
	// conflict included. What trunk already has is not among them.
	Changed []string
	// Unrelated is a branch without a commit in common with trunk, and Missing a
	// commit that this repository does not have. Nothing else is known of either,
	// so it may change any file.
	Unrelated, Missing bool
}

// Err is nil when trunk and the branch fit together. Else it is ErrMissing,
// ErrUnrelated or a *ConflictError.
func (m Merge) Err() error {
	switch {
	case m.Missing:
		return ErrMissing
	case m.Unrelated:
		return ErrUnrelated
	case m.Conflict:
		return &ConflictError{Files: m.ConflictFiles}
	}
	return nil
}

// Merges joins trunk with each of the commits and changes no branch. It starts
// two git processes for any number of commits, and one more for each one that is
// Unrelated or Missing. Both arguments are object ids, as Tips returns
// them.
func (t *Trunk) Merges(ctx context.Context, trunk string, commits []string) ([]Merge, error) {
	if len(commits) == 0 {
		return nil, nil
	}
	// Trunk joined with itself comes first and gives its tree without another
	// process.
	all := append([]string{trunk}, commits...)
	var merges []Merge
	for len(merges) < len(all) {
		got, err := t.mergeTree(ctx, trunk, all[len(merges):])
		merges = append(merges, got...)
		if err == nil {
			continue
		}
		// Git stops at the first commit that it cannot join.
		if len(merges) == 0 || len(merges) == len(all) {
			return nil, err
		}
		switch {
		case strings.Contains(err.Error(), "not something we can merge"):
			merges = append(merges, Merge{Missing: true})
		case strings.Contains(err.Error(), "refusing to merge unrelated histories"):
			merges = append(merges, Merge{Unrelated: true})
		default:
			return nil, err
		}
	}
	base := merges[0].Tree
	merges = merges[1:]
	return merges, t.addChanged(ctx, base, merges)
}

// mergeTree joins trunk with each of the commits. After an error, it returns
// the results of the commits before the one that failed.
func (t *Trunk) mergeTree(ctx context.Context, trunk string, commits []string) ([]Merge, error) {
	var input strings.Builder
	for _, c := range commits {
		fmt.Fprintf(&input, "%s %s\n", trunk, c)
	}
	// Without GIT_ATTR_SOURCE, the merge rules would come from the
	// .gitattributes of whatever is checked out. The errors are read, so they
	// must be in English.
	out, gitErr := t.repo.RunInput(ctx, []string{"GIT_ATTR_SOURCE=" + trunk, "LC_ALL=C"}, []byte(input.String()),
		"merge-tree", "--write-tree", "--stdin", "--name-only", "--no-messages")
	merges, err := parseMerges(string(out))
	if err == nil && gitErr == nil && len(merges) != len(commits) {
		err = fmt.Errorf("trunk: merge-tree gave %d results for %d merges", len(merges), len(commits))
	}
	if gitErr != nil {
		err = gitErr
	}
	return merges, err
}

// parseMerges reads the output of merge-tree --stdin. Each result is the word
// 1 for a clean merge or 0 for a conflict, the tree, the files in conflict and
// an empty word, all of them ended by NUL.
func parseMerges(out string) ([]Merge, error) {
	var merges []Merge
	for out != "" {
		result, rest, ok := strings.Cut(out, "\x00\x00")
		word := strings.Split(result, "\x00")
		if !ok || len(word) < 2 || word[0] != "0" && word[0] != "1" {
			return nil, fmt.Errorf("trunk: unexpected merge-tree result %q", result)
		}
		merges = append(merges, Merge{Tree: word[1], Conflict: word[0] == "0", ConflictFiles: word[2:]})
		out = rest
	}
	return merges, nil
}

// addChanged fills in the files that differ between the tree of trunk and each
// merged tree.
func (t *Trunk) addChanged(ctx context.Context, base string, merges []Merge) error {
	var trees []string
	var joined []*Merge
	for i := range merges {
		if m := &merges[i]; !m.Missing && !m.Unrelated {
			trees, joined = append(trees, m.Tree), append(joined, m)
		}
	}
	diffs, err := t.compare(ctx, base, trees)
	if err != nil {
		return err
	}
	for i, m := range joined {
		m.Changed = slices.Clone(m.ConflictFiles)
		for _, d := range diffs[i] {
			m.Changed = append(m.Changed, d.path)
		}
		slices.Sort(m.Changed)
		m.Changed = slices.Compact(m.Changed)
	}
	return nil
}
