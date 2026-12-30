package trunk

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// DisplacedError means that a commit would change a path that it was not asked
// to add or remove. Nothing was pushed, and a person must act.
type DisplacedError struct {
	Path   string
	Reason string
}

func (e *DisplacedError) Error() string {
	return fmt.Sprintf("spindle must not change %s: %s; nothing was pushed", e.Path, e.Reason)
}

// guard is the only rule for what a commit of spindle may do to the files of
// others: nothing. It compares the tree that c was applied to with the result.
// The error is a *DisplacedError.
func (t *Trunk) guard(ctx context.Context, tree, result string, c Change) error {
	diffs, err := t.compare(ctx, tree, []string{result})
	if err != nil {
		return err
	}
	for _, d := range diffs[0] {
		put := slices.ContainsFunc(c.Put, func(f File) bool { return f.Path == d.path })
		removed := d.gone && slices.ContainsFunc(c.Remove, func(p string) bool { return p == d.path || inside(d.path, p) })
		if !put && !removed {
			return &DisplacedError{Path: d.path, Reason: c.obstacle(d)}
		}
	}
	return nil
}

// obstacle says why the change does not fit beside a path.
func (c Change) obstacle(d diff) string {
	for _, f := range c.Put {
		if inside(f.Path, d.path) {
			kind := "file"
			switch d.oldMode {
			case "120000":
				kind = "symlink"
			case "160000":
				kind = "submodule"
			}
			return fmt.Sprintf("it is a %s, and %s needs a folder there; give one of them another path", kind, f.Path)
		}
		if inside(d.path, f.Path) {
			return fmt.Sprintf("it is in the folder %s, and a file must go there; give the folder another path", f.Path)
		}
	}
	return "the change does not name it"
}

func inside(p, folder string) bool { return strings.HasPrefix(p, folder+"/") }
