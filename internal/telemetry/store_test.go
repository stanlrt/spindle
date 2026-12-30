package telemetry

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStoreMissingDoesNotCreateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nonexistent")
	s := Open(dir)

	res, err := s.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll on missing dir: %v", err)
	}
	if len(res.Events) != 0 || res.CorruptLines != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("ReadAll created store dir unexpectedly: err=%v", err)
	}

	cres, err := s.Compact()
	if err != nil {
		t.Fatalf("Compact on missing file: %v", err)
	}
	if cres.Kept != 0 || cres.Dropped != 0 {
		t.Fatalf("unexpected compact result: %+v", cres)
	}
}

func TestStoreAppendReadAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)

	// Invalid record is rejected without writing.
	bad := validRecord()
	bad.Outcome = Outcome("invalid")
	if err := s.AppendRecord(bad); err == nil {
		t.Fatal("expected AppendRecord to reject invalid record")
	}

	r1 := validRecord()
	r1.TaskID = "task-1"
	r1.CompactionCount = nil
	if err := s.AppendRecord(r1); err != nil {
		t.Fatalf("AppendRecord r1: %v", err)
	}

	r2 := validRecord()
	r2.TaskID = "task-2"
	r2.CompactionCount = intPtr(0)
	r2.RecordedAt = r1.RecordedAt.Add(time.Hour)
	if err := s.AppendRecord(r2); err != nil {
		t.Fatalf("AppendRecord r2: %v", err)
	}

	esc := validEscape()
	esc.TaskID = "task-1"
	esc.RecordedAt = r1.RecordedAt.Add(6 * time.Hour)
	if err := s.AppendEscape(esc); err != nil {
		t.Fatalf("AppendEscape: %v", err)
	}

	// Simulate an interior invalid-schema line and a crash-truncated trailing line.
	f, err := os.OpenFile(s.Path(), os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open telemetry.jsonl: %v", err)
	}
	corruptPayload := "\n" +
		`{"kind":"record","record":{"schema":99,"task_id":"bad"}}` + "\n" +
		`{"kind":"record","record":{"schema":1,"task_id":"truncated`
	if _, err := f.WriteString(corruptPayload); err != nil {
		t.Fatalf("append corrupt payload: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close telemetry.jsonl: %v", err)
	}

	res, err := s.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll after crash corruption: %v", err)
	}
	if len(res.Records) != 2 {
		t.Fatalf("Records = %d, want 2", len(res.Records))
	}
	if len(res.Escapes) != 1 {
		t.Fatalf("Escapes = %d, want 1", len(res.Escapes))
	}
	if res.CorruptLines != 2 {
		t.Fatalf("CorruptLines = %d, want 2", res.CorruptLines)
	}
	if res.Records[0].CompactionCount != nil {
		t.Fatalf("r1 CompactionCount = %v, want nil", res.Records[0].CompactionCount)
	}
	if res.Records[1].CompactionCount == nil || *res.Records[1].CompactionCount != 0 {
		t.Fatalf("r2 CompactionCount = %v, want 0", res.Records[1].CompactionCount)
	}

	// Appending a new valid record directly after a crash-truncated trailing line
	// (with no trailing newline) must start on a fresh line and never merge with
	// the corrupt fragment.
	r3 := validRecord()
	r3.TaskID = "task-3-post-crash"
	r3.RecordedAt = r2.RecordedAt.Add(time.Hour)
	if err := s.AppendRecord(r3); err != nil {
		t.Fatalf("AppendRecord after truncated line: %v", err)
	}

	resPostAppend, err := s.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll after post-crash append: %v", err)
	}
	if len(resPostAppend.Records) != 3 {
		t.Fatalf("Records after post-crash append = %d, want 3", len(resPostAppend.Records))
	}
	if resPostAppend.Records[2].TaskID != "task-3-post-crash" {
		t.Fatalf("Records[2].TaskID = %q, want task-3-post-crash", resPostAppend.Records[2].TaskID)
	}
	if resPostAppend.CorruptLines != 2 {
		t.Fatalf("CorruptLines after post-crash append = %d, want 2", resPostAppend.CorruptLines)
	}

	// Compact drops corrupt lines atomically while preserving all 4 valid events.
	cres, err := s.Compact()
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if cres.Kept != 4 || cres.Dropped != 2 {
		t.Fatalf("Compact = %+v, want Kept=4 Dropped=2", cres)
	}

	res2, err := s.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll after Compact: %v", err)
	}
	if len(res2.Events) != 4 || res2.CorruptLines != 0 {
		t.Fatalf("post-compact ReadAll = %d events, %d corrupt", len(res2.Events), res2.CorruptLines)
	}
}

func TestStoreLongLine(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)

	esc := validEscape()
	esc.Reason = strings.Repeat("x", 100*1024) // > 64 KiB bufio.Scanner limit
	if err := s.AppendEscape(esc); err != nil {
		t.Fatalf("AppendEscape long reason: %v", err)
	}

	res, err := s.ReadAll()
	if err != nil {
		t.Fatalf("ReadAll long line: %v", err)
	}
	if len(res.Escapes) != 1 || len(res.Escapes[0].Reason) != 100*1024 {
		t.Fatalf("unexpected long-line result: count=%d corrupt=%d", len(res.Escapes), res.CorruptLines)
	}
}

func TestStoreConcurrentAppendsRace(t *testing.T) {
	dir := t.TempDir()
	s := OpenWithLockWait(dir, 10*time.Second)

	const workers = 8
	const perWorker = 15

	base := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	errCh := make(chan error, workers*perWorker)

	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range perWorker {
				r := validRecord()
				r.TaskID = fmt.Sprintf("task-w%d-i%d", worker, i)
				r.RecordedAt = base.Add(time.Duration(worker*perWorker+i) * time.Minute)
				if err := s.AppendRecord(r); err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}

	// Concurrent reader and compactor while appends happen.
	var auxWG sync.WaitGroup
	auxWG.Add(2)
	go func() {
		defer auxWG.Done()
		for range 10 {
			if _, err := s.ReadAll(); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer auxWG.Done()
		for range 5 {
			if _, err := s.Compact(); err != nil {
				errCh <- err
				return
			}
		}
	}()

	wg.Wait()
	auxWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent store error: %v", err)
	}

	res, err := s.ReadAll()
	if err != nil {
		t.Fatalf("final ReadAll: %v", err)
	}
	if len(res.Records) != workers*perWorker || res.CorruptLines != 0 {
		t.Fatalf("got %d records (%d corrupt), want %d records (0 corrupt)",
			len(res.Records), res.CorruptLines, workers*perWorker)
	}
}

func writeTimedFile(t *testing.T, path string, data []byte, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func TestPruneRawRecords(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	oldTime := now.Add(-(DefaultRawRecordRetention + 24*time.Hour)) // 91 days old
	exactBoundary := now.Add(-DefaultRawRecordRetention)            // 90 days exact (retain)
	freshTime := now.Add(-10 * 24 * time.Hour)                      // 10 days old

	t.Run("missing and empty records dir", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "records")
		res, err := PruneRawRecords(missing, now, DefaultRawRecordRetention)
		if err != nil {
			t.Fatalf("missing dir error: %v", err)
		}
		if res != (PruneResult{}) {
			t.Fatalf("missing dir result = %+v, want zero", res)
		}

		empty := filepath.Join(t.TempDir(), "empty-records")
		if err := os.MkdirAll(empty, 0o755); err != nil {
			t.Fatal(err)
		}
		res, err = PruneRawRecords(empty, now, DefaultRawRecordRetention)
		if err != nil {
			t.Fatalf("empty dir error: %v", err)
		}
		if res != (PruneResult{}) {
			t.Fatalf("empty dir result = %+v, want zero", res)
		}
	})

	t.Run("invalid arguments and symlink root refused", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := PruneRawRecords("", now, DefaultRawRecordRetention); err == nil {
			t.Fatal("expected error for empty recordsDir")
		}
		if _, err := PruneRawRecords(dir, time.Time{}, DefaultRawRecordRetention); err == nil {
			t.Fatal("expected error for zero now")
		}
		if _, err := PruneRawRecords(dir, now, 0); err == nil {
			t.Fatal("expected error for zero maxAge")
		}
		if _, err := PruneRawRecords(dir, now, -time.Hour); err == nil {
			t.Fatal("expected error for negative maxAge")
		}

		target := filepath.Join(dir, "real")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := PruneRawRecords(link, now, DefaultRawRecordRetention); err == nil {
			t.Fatal("expected error when recordsDir itself is a symlink")
		}
		if _, err := PruneRawRecords(link+string(os.PathSeparator), now, DefaultRawRecordRetention); err == nil {
			t.Fatal("expected error when recordsDir is a symlink with trailing separator")
		}
	})

	t.Run("retention, newest-file-mtime, active lock, and symlink escape safety", func(t *testing.T) {
		base := t.TempDir()
		recordsDir := filepath.Join(base, "records")
		outsideDir := filepath.Join(base, "outside")
		if err := os.MkdirAll(recordsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		outsideFile := filepath.Join(outsideDir, "precious.txt")
		writeTimedFile(t, outsideFile, []byte("do-not-delete"), oldTime)

		// 1. Task with all old attempts -> attempt pruned & empty task wrapper removed.
		oldPayload := []byte("expired-transcript-data")
		writeTimedFile(t, filepath.Join(recordsDir, "task-expired", "1", "log.txt"), oldPayload, oldTime)

		// 2. Task with one old attempt and one fresh attempt -> only old attempt pruned.
		mixedOldPayload := []byte("old-attempt-bytes")
		writeTimedFile(t, filepath.Join(recordsDir, "task-mixed", "1", "gate.log"), mixedOldPayload, oldTime)
		writeTimedFile(t, filepath.Join(recordsDir, "task-mixed", "2", "gate.log"), []byte("fresh"), freshTime)

		// 3. Newest-file-mtime check: attempt has an old file AND a fresh nested file -> retained.
		writeTimedFile(t, filepath.Join(recordsDir, "task-newest", "1", "old.log"), []byte("old"), oldTime)
		writeTimedFile(t, filepath.Join(recordsDir, "task-newest", "1", "sub", "new.log"), []byte("new"), freshTime)

		// 3b. Empty folder with old parent mtime but fresh nested empty subdir -> retained.
		emptyNestedParent := filepath.Join(recordsDir, "task-empty-fresh-sub", "1")
		emptyNestedChild := filepath.Join(emptyNestedParent, "sub")
		if err := os.MkdirAll(emptyNestedChild, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(emptyNestedChild, freshTime, freshTime); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(emptyNestedParent, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}

		// 4. Exact 90-day boundary -> retained (must be strictly older than maxAge).
		writeTimedFile(t, filepath.Join(recordsDir, "task-boundary", "1", "report.toml"), []byte("edge"), exactBoundary)

		// 5. Flat task folder (no attempt subdirs) older than maxAge -> pruned.
		flatPayload := []byte("flat-expired")
		writeTimedFile(t, filepath.Join(recordsDir, "task-flat-old", "summary.txt"), flatPayload, oldTime)

		// 6. Active lock marker inside old attempt -> skipped safely.
		writeTimedFile(t, filepath.Join(recordsDir, "task-locked", "1", "active.lock"), []byte{}, oldTime)
		writeTimedFile(t, filepath.Join(recordsDir, "task-locked", "1", "log.txt"), []byte("locked"), oldTime)

		// 7. Symlink traps pointing outside recordsDir -> skipped safely, outside untouched.
		topLink := filepath.Join(recordsDir, "symlink-task")
		if err := os.Symlink(outsideDir, topLink); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		nestedLinkDir := filepath.Join(recordsDir, "task-nested-symlink", "1")
		writeTimedFile(t, filepath.Join(nestedLinkDir, "old.log"), []byte("old"), oldTime)
		if err := os.Symlink(outsideFile, filepath.Join(nestedLinkDir, "escape.link")); err != nil {
			t.Fatal(err)
		}

		res, err := PruneRawRecords(recordsDir, now, DefaultRawRecordRetention)
		if err != nil {
			t.Fatalf("PruneRawRecords: %v", err)
		}

		wantDeleted := 3 // task-expired/1, task-mixed/1, task-flat-old
		wantBytes := int64(len(oldPayload) + len(mixedOldPayload) + len(flatPayload))
		if res.DeletedDirs != wantDeleted {
			t.Errorf("DeletedDirs = %d, want %d", res.DeletedDirs, wantDeleted)
		}
		if res.BytesFreed != wantBytes {
			t.Errorf("BytesFreed = %d, want %d", res.BytesFreed, wantBytes)
		}
		if res.RetainedDirs != 4 { // task-mixed/2, task-newest/1, task-empty-fresh-sub/1, task-boundary/1
			t.Errorf("RetainedDirs = %d, want 4", res.RetainedDirs)
		}
		if res.SkippedDirs != 3 { // task-locked/1, symlink-task, task-nested-symlink/1
			t.Errorf("SkippedDirs = %d, want 3", res.SkippedDirs)
		}

		// Verify deletions.
		for _, gone := range []string{
			filepath.Join(recordsDir, "task-expired"),
			filepath.Join(recordsDir, "task-mixed", "1"),
			filepath.Join(recordsDir, "task-flat-old"),
		} {
			if _, err := os.Stat(gone); !os.IsNotExist(err) {
				t.Errorf("expected %s to be deleted, stat err=%v", gone, err)
			}
		}

		// Verify kept paths and untouched outside target.
		for _, kept := range []string{
			filepath.Join(recordsDir, "task-mixed", "2", "gate.log"),
			filepath.Join(recordsDir, "task-newest", "1", "old.log"),
			emptyNestedChild,
			filepath.Join(recordsDir, "task-boundary", "1", "report.toml"),
			filepath.Join(recordsDir, "task-locked", "1", "log.txt"),
			filepath.Join(nestedLinkDir, "old.log"),
			outsideFile,
		} {
			if _, err := os.Stat(kept); err != nil {
				t.Errorf("expected %s to remain intact: %v", kept, err)
			}
		}
	})
}
