package telemetry

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/flock"
)

const (
	// TelemetryFile is the append-only JSONL file inside a store directory.
	TelemetryFile = "telemetry.jsonl"
	storeLockFile = "telemetry.lock"

	// DefaultLockWait is the default timeout for acquiring telemetry.lock.
	DefaultLockWait = 5 * time.Second

	// DefaultRawRecordRetention is the 90-day retention window for raw records.
	DefaultRawRecordRetention = 90 * 24 * time.Hour
)

// Store manages append-only reads, writes, and compaction of telemetry.jsonl.
type Store struct {
	dir      string
	lockWait time.Duration
}

// ReadResult holds all valid events read from telemetry.jsonl along with the
// count of corrupt or truncated lines skipped.
type ReadResult struct {
	Events       []Event
	Records      []Record
	Escapes      []EscapeFollowUp
	CorruptLines int
}

// CompactResult summarizes a telemetry.jsonl compaction pass.
type CompactResult struct {
	Kept    int
	Dropped int
}

// PruneResult summarizes a raw-record retention pruning pass.
type PruneResult struct {
	DeletedDirs  int
	RetainedDirs int
	SkippedDirs  int
	BytesFreed   int64
}

// Open returns a Store rooted at storeDir using DefaultLockWait. Nothing is
// created on disk until the first write.
func Open(storeDir string) *Store {
	return &Store{
		dir:      storeDir,
		lockWait: DefaultLockWait,
	}
}

// OpenWithLockWait returns a Store rooted at storeDir with a custom lock wait
// duration. Non-positive durations fall back to DefaultLockWait.
func OpenWithLockWait(storeDir string, lockWait time.Duration) *Store {
	if lockWait <= 0 {
		lockWait = DefaultLockWait
	}
	return &Store{
		dir:      storeDir,
		lockWait: lockWait,
	}
}

// Path returns the full path to telemetry.jsonl inside the store directory.
func (s *Store) Path() string {
	return filepath.Join(s.dir, TelemetryFile)
}

// AppendRecord validates and appends a behavioral Record event.
func (s *Store) AppendRecord(r Record) error {
	return s.Append(Event{Kind: KindRecord, Record: &r})
}

// AppendEscape validates and appends a post-land EscapeFollowUp event.
func (s *Store) AppendEscape(f EscapeFollowUp) error {
	return s.Append(Event{Kind: KindEscape, Escape: &f})
}

// Append validates e and appends it as one JSONL line under an exclusive file
// lock. Safe for concurrent goroutines and processes.
func (s *Store) Append(e Event) error {
	if s.dir == "" {
		return errors.New("telemetry: store directory is required")
	}
	line, err := marshalEventLine(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("telemetry: create store dir: %w", err)
	}
	unlock, err := flock.Lock(filepath.Join(s.dir, storeLockFile), s.lockWait)
	if err != nil {
		return fmt.Errorf("telemetry: acquire lock: %w", err)
	}
	defer unlock()

	f, err := os.OpenFile(s.Path(), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("telemetry: open %s: %w", TelemetryFile, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("telemetry: stat %s: %w", TelemetryFile, err)
	}
	// If an earlier crash left a truncated trailing line without a terminating
	// newline, start the new valid event on a fresh line so it is not merged
	// into the corrupt fragment.
	if fi.Size() > 0 {
		var last [1]byte
		if _, err := f.ReadAt(last[:], fi.Size()-1); err != nil {
			_ = f.Close()
			return fmt.Errorf("telemetry: read trailing byte of %s: %w", TelemetryFile, err)
		}
		if last[0] != '\n' {
			prefixed := make([]byte, 1+len(line))
			prefixed[0] = '\n'
			copy(prefixed[1:], line)
			line = prefixed
		}
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("telemetry: append %s: %w", TelemetryFile, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("telemetry: sync %s: %w", TelemetryFile, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("telemetry: close %s: %w", TelemetryFile, err)
	}
	return nil
}

// ReadAll reads all valid events from telemetry.jsonl without creating the
// store directory, file, or lock file. Lock-free reads remain safe on
// read-only or missing directories and rely on atomicfile.Write's rename
// semantics during Compact. Malformed, invalid, or truncated trailing lines
// are skipped and counted in ReadResult.CorruptLines.
func (s *Store) ReadAll() (ReadResult, error) {
	if s.dir == "" {
		return ReadResult{}, errors.New("telemetry: store directory is required")
	}
	f, err := os.Open(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return ReadResult{}, nil
	}
	if err != nil {
		return ReadResult{}, fmt.Errorf("telemetry: open %s: %w", TelemetryFile, err)
	}
	defer f.Close()
	return readStream(f)
}

// Compact rewrites telemetry.jsonl atomically using atomicfile.Write, keeping
// all valid events in order and dropping corrupt or truncated lines.
func (s *Store) Compact() (CompactResult, error) {
	if s.dir == "" {
		return CompactResult{}, errors.New("telemetry: store directory is required")
	}
	if _, err := os.Stat(s.Path()); errors.Is(err, os.ErrNotExist) {
		return CompactResult{}, nil
	} else if err != nil {
		return CompactResult{}, fmt.Errorf("telemetry: stat %s: %w", TelemetryFile, err)
	}
	unlock, err := flock.Lock(filepath.Join(s.dir, storeLockFile), s.lockWait)
	if err != nil {
		return CompactResult{}, fmt.Errorf("telemetry: acquire lock: %w", err)
	}
	defer unlock()

	f, err := os.Open(s.Path())
	if errors.Is(err, os.ErrNotExist) {
		return CompactResult{}, nil
	}
	if err != nil {
		return CompactResult{}, fmt.Errorf("telemetry: open %s: %w", TelemetryFile, err)
	}
	res, readErr := readStream(f)
	_ = f.Close()
	if readErr != nil {
		return CompactResult{}, readErr
	}

	var buf bytes.Buffer
	for _, ev := range res.Events {
		line, err := marshalEventLine(ev)
		if err != nil {
			return CompactResult{}, err
		}
		buf.Write(line)
	}
	if err := atomicfile.Write(s.dir, TelemetryFile, buf.Bytes(), 0o644); err != nil {
		return CompactResult{}, fmt.Errorf("telemetry: compact %s: %w", TelemetryFile, err)
	}
	return CompactResult{
		Kept:    len(res.Events),
		Dropped: res.CorruptLines,
	}, nil
}

func readStream(r io.Reader) (ReadResult, error) {
	var res ReadResult
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			ev, parseErr := unmarshalEventLine(trimmed)
			if parseErr != nil {
				res.CorruptLines++
			} else {
				res.Events = append(res.Events, ev)
				switch ev.Kind {
				case KindRecord:
					res.Records = append(res.Records, *ev.Record)
				case KindEscape:
					res.Escapes = append(res.Escapes, *ev.Escape)
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ReadResult{}, fmt.Errorf("telemetry: read %s: %w", TelemetryFile, err)
		}
	}
	return res, nil
}

// PruneRawRecords deletes raw record folders in recordsDir older than maxAge
// relative to now, based on the newest file modification time inside each
// folder (falling back to the folder's own modification time when empty).
//
// It supports both records/<task>/<attempt>/ and flat records/<task>/ layouts.
// Symlinks, folders containing symlinks or active-lock markers (*.lock, .lock,
// .active), and any path outside recordsDir are skipped safely.
func PruneRawRecords(recordsDir string, now time.Time, maxAge time.Duration) (PruneResult, error) {
	if recordsDir == "" {
		return PruneResult{}, errors.New("telemetry: records directory is required")
	}
	if now.IsZero() {
		return PruneResult{}, errors.New("telemetry: now timestamp is required")
	}
	if maxAge <= 0 {
		return PruneResult{}, fmt.Errorf("telemetry: maxAge must be > 0, got %s", maxAge)
	}

	cleanDir := filepath.Clean(recordsDir)
	info, err := os.Lstat(cleanDir)
	if errors.Is(err, os.ErrNotExist) {
		return PruneResult{}, nil
	}
	if err != nil {
		return PruneResult{}, fmt.Errorf("telemetry: lstat records dir: %w", err)
	}
	if isSymlinkOrReparse(info.Mode()) {
		return PruneResult{}, fmt.Errorf("telemetry: refusing to prune symlink records dir %q", recordsDir)
	}
	if !info.IsDir() {
		return PruneResult{}, fmt.Errorf("telemetry: records path %q is not a directory", recordsDir)
	}

	canonRoot, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		return PruneResult{}, fmt.Errorf("telemetry: resolve records dir: %w", err)
	}
	canonRoot, err = filepath.Abs(canonRoot)
	if err != nil {
		return PruneResult{}, fmt.Errorf("telemetry: abs records dir: %w", err)
	}

	entries, err := os.ReadDir(canonRoot)
	if err != nil {
		return PruneResult{}, fmt.Errorf("telemetry: read records dir: %w", err)
	}

	cutoff := now.Add(-maxAge)
	var res PruneResult

	for _, ent := range entries {
		name := ent.Name()
		childPath := filepath.Join(canonRoot, name)
		if !pathWithinRoot(canonRoot, childPath) {
			res.SkippedDirs++
			continue
		}
		if isSymlinkOrReparse(ent.Type()) {
			res.SkippedDirs++
			continue
		}
		if !ent.IsDir() {
			continue
		}
		if err := pruneTaskDir(canonRoot, childPath, cutoff, &res); err != nil {
			return res, err
		}
	}
	return res, nil
}

func pruneTaskDir(canonRoot, taskDir string, cutoff time.Time, res *PruneResult) error {
	subEntries, err := os.ReadDir(taskDir)
	if err != nil {
		return fmt.Errorf("telemetry: read task records dir: %w", err)
	}

	// Check for active-lock markers or direct non-directory files inside taskDir.
	hasSubdirs := false
	hasDirectFiles := false
	hasSymlink := false
	for _, sub := range subEntries {
		if isLockMarker(sub.Name()) {
			res.SkippedDirs++
			return nil
		}
		if isSymlinkOrReparse(sub.Type()) {
			hasSymlink = true
			continue
		}
		if sub.IsDir() {
			hasSubdirs = true
		} else {
			hasDirectFiles = true
		}
	}

	// Standard layout: records/<task>/<attempt>/ (only attempt subdirectories,
	// possibly alongside symlink entries which are individually skipped).
	if hasSubdirs && !hasDirectFiles {
		deletedAny := false
		for _, sub := range subEntries {
			attemptPath := filepath.Join(taskDir, sub.Name())
			if !pathWithinRoot(canonRoot, attemptPath) {
				res.SkippedDirs++
				continue
			}
			if isSymlinkOrReparse(sub.Type()) {
				res.SkippedDirs++
				continue
			}
			if !sub.IsDir() {
				continue
			}
			deleted, err := pruneLeafDir(canonRoot, attemptPath, cutoff, res)
			if err != nil {
				return err
			}
			if deleted {
				deletedAny = true
			}
		}
		// Remove now-empty parent task directory only when we pruned inside it
		// and nothing remains.
		if deletedAny && !hasSymlink {
			rem, err := os.ReadDir(taskDir)
			if err == nil && len(rem) == 0 && pathWithinRoot(canonRoot, taskDir) {
				_ = os.Remove(taskDir)
			}
		}
		return nil
	}

	// Flat task folder layout (or empty task folder): evaluate taskDir itself.
	if hasSymlink {
		res.SkippedDirs++
		return nil
	}
	_, err = pruneLeafDir(canonRoot, taskDir, cutoff, res)
	return err
}

func pruneLeafDir(canonRoot, dir string, cutoff time.Time, res *PruneResult) (bool, error) {
	if !pathWithinRoot(canonRoot, dir) {
		res.SkippedDirs++
		return false, nil
	}
	scan, err := inspectFolder(canonRoot, dir)
	if err != nil {
		return false, err
	}
	if scan.unsafe {
		res.SkippedDirs++
		return false, nil
	}
	if !scan.newestMtime.Before(cutoff) {
		res.RetainedDirs++
		return false, nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return false, fmt.Errorf("telemetry: remove expired record dir: %w", err)
	}
	res.DeletedDirs++
	res.BytesFreed += scan.totalBytes
	return true, nil
}

type folderScan struct {
	newestMtime time.Time
	hasFiles    bool
	totalBytes  int64
	unsafe      bool
}

// inspectFolder walks dir without following symlinks or reparse points,
// verifying every entry stays within canonRoot and contains no symlinks,
// junctions, or active-lock markers.
func inspectFolder(canonRoot, dir string) (folderScan, error) {
	rootInfo, err := os.Lstat(dir)
	if err != nil {
		return folderScan{}, fmt.Errorf("telemetry: lstat %s: %w", dir, err)
	}
	if isSymlinkOrReparse(rootInfo.Mode()) || !rootInfo.IsDir() {
		return folderScan{unsafe: true}, nil
	}

	var scan folderScan
	newestDirMtime := rootInfo.ModTime()
	var walk func(cur string) error
	walk = func(cur string) error {
		if !pathWithinRoot(canonRoot, cur) {
			scan.unsafe = true
			return nil
		}
		ents, err := os.ReadDir(cur)
		if err != nil {
			return fmt.Errorf("telemetry: read dir %s: %w", cur, err)
		}
		for _, ent := range ents {
			name := ent.Name()
			if isLockMarker(name) {
				scan.unsafe = true
				return nil
			}
			full := filepath.Join(cur, name)
			if !pathWithinRoot(canonRoot, full) {
				scan.unsafe = true
				return nil
			}
			fi, err := os.Lstat(full)
			if err != nil {
				return fmt.Errorf("telemetry: lstat %s: %w", full, err)
			}
			if isSymlinkOrReparse(fi.Mode()) {
				scan.unsafe = true
				return nil
			}
			if fi.IsDir() {
				if mt := fi.ModTime(); mt.After(newestDirMtime) {
					newestDirMtime = mt
				}
				if err := walk(full); err != nil {
					return err
				}
				if scan.unsafe {
					return nil
				}
				continue
			}
			scan.hasFiles = true
			if mt := fi.ModTime(); mt.After(scan.newestMtime) {
				scan.newestMtime = mt
			}
			if fi.Mode().IsRegular() {
				scan.totalBytes += fi.Size()
			}
		}
		return nil
	}

	if err := walk(dir); err != nil {
		return folderScan{}, err
	}
	if !scan.hasFiles {
		scan.newestMtime = newestDirMtime
	}
	return scan, nil
}

// isSymlinkOrReparse reports whether mode indicates a symlink or OS reparse
// point (such as a Windows NTFS directory junction reported as ModeIrregular).
func isSymlinkOrReparse(mode os.FileMode) bool {
	return mode&(os.ModeSymlink|os.ModeIrregular) != 0
}

func isLockMarker(name string) bool {
	return name == ".lock" || name == ".active" || strings.HasSuffix(name, ".lock")
}

func pathWithinRoot(canonRoot, candidate string) bool {
	clean := filepath.Clean(candidate)
	rel, err := filepath.Rel(canonRoot, clean)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}
