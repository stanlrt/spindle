package tomlread

import "github.com/stanlrt/spindle/internal/glob"

// Glob refuses a glob that glob.Check refuses. purpose says what the globs of
// the key list.
func (f *File) Glob(key, g, purpose string) {
	if rule, fix := glob.Check(g, purpose); rule != "" {
		f.Refuse(key, rule, fix)
	}
}
