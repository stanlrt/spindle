package gate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"

	"github.com/stanlrt/spindle/internal/trunk"
)

// Facts are the things outside a gate that its keys depend on.
type Facts struct {
	// Entries lists the files of the commit, as trunk.Entries gives them.
	Entries []trunk.Entry
	// Setup is the command that prepared the checkout, or "".
	Setup string
	// Versions is what Versions returned.
	Versions string
	// Env looks up a variable, as os.LookupEnv does.
	Env func(name string) (value string, ok bool)
}

// runnerVersion changes with the rules by which Run judges a command, so that
// no older result or proof counts.
const runnerVersion = "1"

// ResultKey names all that a result of the gate depends on. A result holds for
// every commit with the same key.
func (g Gate) ResultKey(f Facts) string {
	k := newKey("result")
	g.addTo(k, f)
	k.entries(f.Entries, g.covers)
	return k.sum()
}

// ProofKey names all that a proof of the gate depends on. The files that the
// gate checks are not among them.
func (g Gate) ProofKey(f Facts) string {
	k := newKey("proof")
	g.addTo(k, f)
	k.add(fmt.Sprint(len(g.Plants)))
	for _, p := range g.Plants {
		k.add(p.Name, string(p.Patch), fmt.Sprint(len(p.Folder)))
		for _, file := range p.Folder {
			k.add(file.Path, fmt.Sprint(file.Exec), string(file.Data))
		}
	}
	return k.sum()
}

// addTo adds what both keys share. Blocks is left out: an approval changes no
// result, and it would void the very proof that it rests on.
func (g Gate) addTo(k key, f Facts) {
	k.add(runnerVersion, g.Name, g.Rule, g.Source, g.Owner, g.Cmd, g.Versions, g.Budget.String(), string(g.When))
	k.list(g.Inputs)
	k.list(g.Owns)
	k.list(g.Env)
	for _, name := range g.Env {
		value, set := f.Env(name)
		k.add(fmt.Sprint(set), value)
	}
	k.add(f.Setup, f.Versions)
	k.entries(f.Entries, func(file string) bool { return matchAny(g.Owns, file) })
}

// key collects parts. Each one is written with its length, so that no two
// lists of parts look the same.
type key struct{ hash hash.Hash }

func newKey(kind string) key {
	k := key{sha256.New()}
	k.add(kind)
	return k
}

func (k key) add(parts ...string) {
	for _, p := range parts {
		fmt.Fprintf(k.hash, "%d:%s", len(p), p)
	}
}

func (k key) list(parts []string) {
	k.add(fmt.Sprint(len(parts)))
	k.add(parts...)
}

func (k key) entries(all []trunk.Entry, wanted func(file string) bool) {
	for _, e := range all {
		if wanted(e.Path) {
			k.add(e.Path, e.Mode, e.OID)
		}
	}
	k.add("end")
}

func (k key) sum() string { return hex.EncodeToString(k.hash.Sum(nil)) }
