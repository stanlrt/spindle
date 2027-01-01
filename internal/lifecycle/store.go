package lifecycle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/flock"
)

// The files of the store.
const (
	stateLock   = "state.lock"
	harnessFile = "harness.json"
	logFile     = "log.jsonl"
	tasksDir    = "tasks"
	recordExt   = ".json"
	brokenExt   = ".unreadable" // follows recordExt, and a number may follow it
)

// Store keeps the records of one repository. Every change is one step under a
// short lock, so several processes may use the same folder.
type Store struct {
	dir    string
	limits Limits
	now    func() time.Time
	// write replaces a file. A test puts a crash into it.
	write func(dir, name string, data []byte, perm os.FileMode) error
	// writeLog appends a line to the log. A test lets it fail.
	writeLog func(*os.File, []byte) error
}

// Open returns the store in dir, which is spindle/ in the common git folder.
// Nothing is created before the first change.
func Open(dir string, limits Limits, now func() time.Time) *Store {
	return &Store{dir: dir, limits: limits, now: now, write: atomicfile.Write, writeLog: appendLine}
}

// UnreadableError is a record that this version cannot read. It is never
// overwritten in silence.
type UnreadableError struct {
	Task string
	Err  error
}

func (e *UnreadableError) Error() string {
	return fmt.Sprintf("the record of %s cannot be read: %v\nfinish the task with the spindle that wrote it, or start over in its worktree:\n  spindle task reply %s \"<text>\" --fresh", e.Task, e.Err, e.Task)
}

func (e *UnreadableError) Unwrap() error { return e.Err }

// LogError tells that a change counts, but that its line in the log is missing.
type LogError struct{ Err error }

func (e *LogError) Error() string {
	return "the change counts, but it is not in the log: " + e.Err.Error()
}

func (e *LogError) Unwrap() error { return e.Err }

// Apply reads the record of a task, applies the change and writes what is new.
// The line of the log is written first, so no step is without one. A crash or a
// fault after it leaves a line whose step did not happen, see logEntry. The
// harnesses are written before the record: after a crash between the two the
// same change comes again, and noting it twice changes nothing.
//
// Its error is a *Refusal, an *UnreadableError, a *LogError beside a valid
// result, or a fault of the machine.
func (s *Store) Apply(id string, c Change) (Result, error) {
	if err := checkID(id); err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(filepath.Join(s.dir, tasksDir), 0o755); err != nil {
		return Result{}, err
	}
	unlock, err := flock.Lock(filepath.Join(s.dir, stateLock), s.limits.LockWait)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	if err := s.sweep(); err != nil {
		return Result{}, err
	}
	r, err := s.Record(id)
	var setAside string
	var noLine *LogError
	if unreadable := (*UnreadableError)(nil); errors.As(err, &unreadable) {
		switch change := c.(type) {
		case Reply:
			if !change.Fresh {
				return Result{}, err
			}
			// Without its line in the log, starting over counts all the same.
			if r, setAside, err = s.startOver(id); errors.As(err, &noLine) {
				err = nil
			}
		case Input:
			if change.Event != EventClosed {
				return Result{}, err
			}
			// Trunk closed the task; set the unreadable record aside and clean up.
			if setAside, err = s.setAside(id); err == nil {
				r = newRecord(id)
				r.Branch, r.Worktree = change.Branch, change.Worktree
			}
		default:
			return Result{}, err
		}
	}
	if err != nil {
		return Result{}, err
	}
	res, err := s.apply(r, c)
	res.SetAside = setAside
	if err == nil && noLine != nil {
		return res, noLine
	}
	return res, err
}

// apply runs under the lock.
func (s *Store) apply(r Record, c Change) (Result, error) {
	f, err := s.Facts()
	if err != nil {
		return Result{}, err
	}
	log, err := os.OpenFile(filepath.Join(s.dir, logFile), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return Result{}, err
	}
	defer log.Close()
	res, refusal := Apply(r, f, c)
	if res.Remove || !reflect.DeepEqual(r, res.Record) {
		res.Record.Step = r.Step + 1
	}
	noLine := s.log(log, newEntry(f.Now, r, c, res, refusal))
	if err := s.save(r, f.Harnesses, res); err != nil {
		return Result{}, err
	}
	if noLine != nil && refusal == nil {
		return res, &LogError{noLine}
	}
	return res, refusal
}

func (s *Store) save(old Record, harnesses Harnesses, res Result) error {
	if !res.Harnesses.equal(harnesses) {
		if err := s.writeJSON(s.dir, harnessFile, harnessesFile{schema, res.Harnesses}); err != nil {
			return err
		}
	}
	dir, name := filepath.Join(s.dir, tasksDir), old.Task+recordExt
	if res.Remove {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if reflect.DeepEqual(old, res.Record) {
		return nil
	}
	return s.writeJSON(dir, name, res.Record)
}

// Record reads one record. A task without one is planned. Files are replaced as
// a whole, so no lock is needed.
func (s *Store) Record(id string) (Record, error) {
	if err := checkID(id); err != nil {
		return Record{}, err
	}
	data, err := os.ReadFile(filepath.Join(s.dir, tasksDir, id+recordExt))
	if errors.Is(err, fs.ErrNotExist) {
		return newRecord(id), nil
	}
	if err != nil {
		return Record{}, err
	}
	r, err := decodeRecord(id, data)
	if err != nil {
		return Record{}, &UnreadableError{Task: id, Err: err}
	}
	return r, nil
}

// decodeRecord refuses what this version does not know. It would lose an
// unknown field with the next write.
func decodeRecord(id string, data []byte) (Record, error) {
	var head struct {
		Schema int `json:"schema"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return Record{}, err
	}
	if head.Schema != schema {
		return Record{}, fmt.Errorf("its schema is %d, and this spindle knows only %d", head.Schema, schema)
	}
	var r Record
	if err := decode(data, &r); err != nil {
		return Record{}, err
	}
	switch {
	case !slices.Contains(states, r.State):
		return Record{}, fmt.Errorf("its state %q is unknown", r.State)
	case r.Task != id:
		return Record{}, fmt.Errorf("it is about the task %q", r.Task)
	}
	return r, nil
}

func decode(data []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(into)
}

// Records reads every record, sorted by task. The error joins an
// *UnreadableError for each one that cannot be read; the others are valid.
func (s *Store) Records() ([]Record, error) {
	files, err := os.ReadDir(filepath.Join(s.dir, tasksDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []Record
	var errs []error
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), recordExt)
		if !ok || strings.Contains(f.Name(), atomicfile.TempMark) {
			continue
		}
		r, err := s.Record(id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if r.State == Planned && len(r.Corrections) == 0 && r.Refusal.Reason == "" {
			continue // removed since the folder was listed
		}
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}

type harnessesFile struct {
	Schema    int       `json:"schema"`
	Harnesses Harnesses `json:"harnesses"`
}

// Harnesses reads what is known about the harnesses.
func (s *Store) Harnesses() (Harnesses, error) {
	path := filepath.Join(s.dir, harnessFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Harnesses{}, nil
	}
	if err != nil {
		return nil, err
	}
	var file harnessesFile
	err = decode(data, &file)
	if err == nil && file.Schema != schema {
		err = fmt.Errorf("its schema is %d, and this spindle knows only %d", file.Schema, schema)
	}
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read: %w\nuse the spindle that wrote it, or delete the file: only the failures of the harnesses are lost", path, err)
	}
	return file.Harnesses, nil
}

// Facts reads what a change needs to know beside its record. A record that
// cannot be read counts as a used slot, because its session may work.
func (s *Store) Facts() (Facts, error) {
	harnesses, err := s.Harnesses()
	if err != nil {
		return Facts{}, err
	}
	f := Facts{Now: s.now(), Limits: s.limits, Harnesses: harnesses}
	records, err := s.Records()
	f.Slots = CountSlots(records, f)
	f.LanesUsed = CountLanes(records)
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if unreadable := (*UnreadableError)(nil); !errors.As(e, &unreadable) {
				return Facts{}, e
			}
			f.Slots.Used++
		}
	} else if err != nil {
		return Facts{}, err
	}
	return f, nil
}

// startOver replaces a record that cannot be read by that of a task whose
// branch was found without one. It also returns the file that keeps the old
// record. Its error may be a *LogError.
func (s *Store) startOver(id string) (Record, string, error) {
	kept, err := s.setAside(id)
	if err != nil {
		return Record{}, "", err
	}
	res, err := s.apply(newRecord(id), Input{Event: EventBranchFound, Text: "its old record cannot be read and is kept in " + kept})
	return res.Record, kept, err
}

// Copy is a record that could not be read when its task started over.
type Copy struct {
	Task string
	Path string
}

// SetAside lists the copies of unreadable records, sorted by file name. They
// may hold corrections, so only a person deletes them, also after the task has
// ended.
func (s *Store) SetAside() ([]Copy, error) {
	dir := filepath.Join(s.dir, tasksDir)
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []Copy
	for _, f := range files {
		id, _, ok := strings.Cut(f.Name(), recordExt+brokenExt)
		if ok && !strings.Contains(f.Name(), atomicfile.TempMark) {
			out = append(out, Copy{Task: id, Path: filepath.Join(dir, f.Name())})
		}
	}
	return out, nil
}

// setAside copies the record of a task to a name that is free. SetAside lists
// it.
func (s *Store) setAside(id string) (string, error) {
	dir := filepath.Join(s.dir, tasksDir)
	data, err := os.ReadFile(filepath.Join(dir, id+recordExt))
	if err != nil {
		return "", err
	}
	name := id + recordExt + brokenExt
	for n := 2; ; n++ {
		path := filepath.Join(dir, name)
		old, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return path, s.write(dir, name, data, 0o644)
		case err != nil:
			return "", err
		case bytes.Equal(old, data): // an earlier try to start over was interrupted
			return path, nil
		}
		name = fmt.Sprintf("%s%s%s.%d", id, recordExt, brokenExt, n)
	}
}

// sweep removes the leftovers of a write that was killed. The caller holds the
// lock, so no write is under way. Only temp files owned by Store are swept so
// concurrent writers in s.dir under other locks (e.g. upkeep.json) are never
// deleted mid-rename.
func (s *Store) sweep() error {
	for _, spec := range []struct {
		dir    string
		prefix string
	}{
		{s.dir, harnessFile + atomicfile.TempMark},
		{filepath.Join(s.dir, tasksDir), ""},
	} {
		files, err := os.ReadDir(spec.dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			name := f.Name()
			if spec.prefix != "" {
				if !strings.HasPrefix(name, spec.prefix) {
					continue
				}
			} else if !strings.Contains(name, atomicfile.TempMark) {
				continue
			}
			if err := os.Remove(filepath.Join(spec.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (s *Store) writeJSON(dir, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return s.write(dir, name, append(data, '\n'), 0o644)
}

// ErrNoID means that a text cannot be the id of a task.
var ErrNoID = errors.New("no task id")

// checkID keeps a task id that was typed by a person inside the folder.
func checkID(id string) error {
	if id == "" || strings.HasPrefix(id, ".") || strings.ContainsAny(id, `/\:`) {
		return fmt.Errorf("%q is %w", id, ErrNoID)
	}
	return nil
}

// logEntry is one line of the log. It is written before the record. If the
// record then stays as it was, because the process was killed or the disk is
// full, the step did not happen. The next step of the task has the same number
// then, and until it comes the number in the record is lower.
type logEntry struct {
	At   time.Time `json:"at"`
	Task string    `json:"task"`
	// Step is the number of the step in the record, 0 if the change does not
	// touch the record.
	Step int `json:"step,omitempty"`
	// Change is the type of the change, With its content.
	Change  string          `json:"change"`
	With    Change          `json:"with"`
	From    State           `json:"from"`
	To      State           `json:"to"`
	Attempt int             `json:"attempt,omitempty"`
	Row     string          `json:"row,omitempty"`
	Guards  map[string]bool `json:"guards,omitempty"`
	Effects []Effect        `json:"effects,omitempty"`
	Dropped string          `json:"dropped,omitempty"`
	Refused string          `json:"refused,omitempty"`
	Removed bool            `json:"removed,omitempty"`
}

func newEntry(now time.Time, before Record, c Change, res Result, refusal error) logEntry {
	e := logEntry{
		At: now, Task: before.Task, Change: strings.ToLower(reflect.TypeOf(c).Name()), With: c,
		From: before.State, To: res.Record.State, Attempt: res.Record.Attempt, Row: res.Row, Guards: res.Guards,
		Effects: res.Effects, Dropped: res.Dropped, Removed: res.Remove,
	}
	if res.Record.Step != before.Step {
		e.Step = res.Record.Step
	}
	if refusal != nil {
		e.Refused = refusal.Error()
		if r := (*Refusal)(nil); errors.As(refusal, &r) {
			e.Refused = r.Why
		}
	}
	return e
}

func (s *Store) log(f *os.File, e logEntry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return s.writeLog(f, append(line, '\n'))
}

// appendLine writes a line at the end. A line that was cut off by a crash is
// ended first, so that it spoils no other.
func appendLine(f *os.File, line []byte) error {
	if end, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	} else if end > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, end-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, err := f.Write(line)
	return err
}
