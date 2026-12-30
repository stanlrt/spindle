package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/graph"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/state"
)

// Dispatch facts (S17.8, F47, D20). check-shell writes one JSON fact per
// agent call at Store.DispatchPath(step, attempt); spindle check counts its
// blocks of an issued step with no fact in <fact path>.blocks.
const (
	// dispatchBlockCap is the most turn ends check blocks for one step's
	// attempt.
	dispatchBlockCap = 2
	// blocksSuffix names a fact path's block counter.
	blocksSuffix = ".blocks"
	// factTempPrefix starts the temp files check-shell writes a fact through.
	factTempPrefix = ".dispatch-"
	// countLockSuffix names a block counter's lock file.
	countLockSuffix = ".lock"
	// dispatchCountLock bounds the wait for another check of the same
	// counter; on timeout the check does not block (fails open).
	dispatchCountLock = 2 * time.Second
)

// dispatchFact is the file check-shell writes for an agent call.
type dispatchFact struct {
	Dispatched string `json:"dispatched"`
	Harness    string `json:"harness"`
}

// readFact reads the dispatch fact at path; ok is false when it is missing or
// malformed (the hook fails open, so a bad fact counts as none).
func readFact(path string) (f dispatchFact, at time.Time, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &f) != nil {
		return dispatchFact{}, time.Time{}, false
	}
	at, err = time.Parse(time.RFC3339, f.Dispatched)
	if err != nil {
		return dispatchFact{}, time.Time{}, false
	}
	return f, at.UTC(), true
}

// readBlockCount reads a block counter; 0 when it is missing or malformed.
func readBlockCount(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// writeBlockCount writes a block counter atomically, so a reader never sees
// a torn file. Callers hold the counter's lock (withBlockCount).
func writeBlockCount(path string, n int) error {
	return state.WriteFileAtomic(filepath.Dir(path), filepath.Base(path), []byte(strconv.Itoa(n)+"\n"))
}

// withBlockCount runs f with the counter at path read under the counter's
// file lock (<path>.lock), as S6.3's stop-guard counter counts, so
// concurrent checks never count the same block and the cap holds. It
// reports false, without calling f, when the lock cannot be taken within
// dispatchCountLock: the caller then does not block (fails open).
func withBlockCount(path string, f func(n int)) bool {
	unlock, err := flock.Lock(path+countLockSuffix, dispatchCountLock)
	if err != nil {
		return false
	}
	defer unlock()
	f(readBlockCount(path))
	return true
}

// readDispatch runs before facts(): the dispatch fact of each running agent
// record's current attempt sets rec.Dispatched once, at the fact's time, so a
// replayed pass sets the same value. An archived record or another attempt's
// fact never counts. A read-only pass sets it in memory only. A locked pass
// also writes the ledger note of each step whose block cap was reached.
func (p *pass) readDispatch() {
	for _, id := range sortedKeys(p.rs.Steps) {
		rec := p.rs.Steps[id]
		if state.Archived(id) || rec.State != state.StepRunning || rec.Kind != model.StepKindAgent || rec.Dispatched != nil {
			continue
		}
		if _, at, ok := readFact(p.store.DispatchPath(id, rec.Attempt)); ok {
			rec.Dispatched = &at
		}
	}
	if p.mark {
		p.dispatchCapNotes()
	}
}

// dispatchCapNotes writes one ledger note per step attempt whose block
// counter reached the cap, then moves the counter past the cap so the note
// is written once. Archived records count, so a step re-emitted after its
// cap still gets its note. The note is written only after the counter moved,
// so a counter that cannot be written never repeats the note on every pass;
// a crash between the two loses that one note.
func (p *pass) dispatchCapNotes() {
	seen := map[string]bool{}
	for _, key := range sortedKeys(p.rs.Steps) {
		rec := p.rs.Steps[key]
		if rec.Kind != model.StepKindAgent || rec.ID == "" {
			continue
		}
		path := p.store.DispatchPath(rec.ID, rec.Attempt) + blocksSuffix
		if seen[path] {
			continue
		}
		seen[path] = true
		if readBlockCount(path) != dispatchBlockCap {
			continue
		}
		noted := false
		withBlockCount(path, func(n int) {
			noted = n == dispatchBlockCap && writeBlockCount(path, dispatchBlockCap+1) == nil
		})
		if noted {
			p.note(rec.ID, stepTask(rec.ID), "dispatch block cap reached for %s: check blocked %d turn ends and no agent started", rec.ID, dispatchBlockCap)
		}
	}
}

// dispatchBlocks returns the Undispatched ids check blocks a turn end for
// (D20): only when the active harness (cfg.Harness, as NextFormat uses)
// declares the pre-tool-agent-call feature and a fact of this run carries
// its name. An id whose block counter reached the cap is dropped; the
// counter of each kept id goes up by one, under the counter's lock. The
// counter (and its lock file) is the only file check writes, and only for a
// step it may block. spindle wait's read-only evaluation never calls it.
func (p *pass) dispatchBlocks(d *graph.Decision) []string {
	if len(d.Undispatched) == 0 || !dispatchHarnessRegistered(p.cfg.Harness) || !p.harnessWroteFact(p.cfg.Harness) {
		return nil
	}
	var kept []string
	for _, id := range d.Undispatched {
		rec := p.rs.Steps[id]
		if rec == nil {
			continue
		}
		path := p.store.DispatchPath(id, rec.Attempt) + blocksSuffix
		// A counter that cannot be locked or written does not block: the
		// cap must hold.
		block := false
		withBlockCount(path, func(n int) {
			block = n < dispatchBlockCap && writeBlockCount(path, n+1) == nil
		})
		if block {
			kept = append(kept, id)
		}
	}
	return kept
}

// harnessWroteFact reports whether a dispatch fact of this run, of any step
// or attempt (archived included), carries harness's name.
func (p *pass) harnessWroteFact(harness string) bool {
	dir := filepath.Dir(p.store.DispatchPath("x", 1))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasSuffix(name, blocksSuffix) || strings.HasSuffix(name, countLockSuffix) ||
			strings.HasPrefix(name, factTempPrefix) || strings.Contains(name, state.TempMark) {
			continue
		}
		if f, _, ok := readFact(filepath.Join(dir, name)); ok && f.Harness == harness {
			return true
		}
	}
	return false
}
