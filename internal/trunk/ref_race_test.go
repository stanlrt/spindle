package trunk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTransientGitErrClassifiers(t *testing.T) {
	t.Parallel()
	worktreeCases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"bad object worktrees HEAD", errors.New("git fetch: exit status 128: fatal: bad object worktrees/upkeep-g1-abc/HEAD"), true},
		{"missing commondir", errors.New("git fetch: exit status 128: fatal: failed to read /repo/.git/worktrees/t004/commondir: No such file or directory"), true},
		{"empty commondir mid-create", errors.New("git fetch: exit status 128: fatal: failed to read .git/worktrees/wt-0-12/commondir: Success"), true},
		{"invalid worktrees dir path", errors.New("git fetch: exit status 1: fatal: Invalid path '/repo/.git/worktrees': No such file or directory"), true},
		{"bad normal commit", errors.New("git fetch: exit status 128: fatal: bad object deadbeefdeadbeef"), false},
		{"permission denied commondir", errors.New("git fetch: exit status 128: fatal: failed to read /repo/.git/worktrees/t004/commondir: Permission denied"), false},
		{"unrelated parent dir named worktrees on failed to read", errors.New("git fetch: exit status 128: fatal: failed to read /srv/worktrees/myrepo/.git/HEAD: No such file or directory"), false},
		{"unrelated parent dir named worktrees on Invalid path", errors.New("git fetch: exit status 1: fatal: Invalid path '/srv/worktrees/myrepo': No such file or directory"), false},
	}
	for _, tc := range worktreeCases {
		t.Run("worktree/"+tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isTransientWorktreeErr(tc.err); got != tc.want {
				t.Errorf("isTransientWorktreeErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	refLockCases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"ref lock file exists", errors.New("git update-ref --stdin: exit status 128: fatal: cannot lock ref 'refs/spindle/candidate/a/abc': Unable to create '/repo/.git/refs/spindle/candidate/a/abc.lock': File exists."), true},
		{"ref lock parent dir pruned", errors.New("git update-ref: exit status 128: fatal: update_ref failed for ref 'refs/spindle/candidate/a/abc': cannot lock ref 'refs/spindle/candidate/a/abc': Unable to create '/repo/.git/refs/spindle/candidate/a/abc.lock': No such file or directory"), true},
		{"ref parent dir create race", errors.New("git update-ref: exit status 128: fatal: update_ref failed for ref 'refs/spindle/candidate/a/abc': cannot lock ref 'refs/spindle/candidate/a/abc': unable to create directory for .git/refs/spindle/candidate/a/abc"), true},
		{"ref parent dir permission denied is permanent", errors.New("git update-ref: exit status 128: fatal: update_ref failed for ref 'refs/spindle/candidate/a/abc': cannot lock ref 'refs/spindle/candidate/a/abc': unable to create directory for .git/refs/spindle/candidate/a/abc: Permission denied"), false},
		{"ref parent dir no space left is permanent", errors.New("git update-ref: exit status 128: fatal: update_ref failed for ref 'refs/spindle/candidate/a/abc': cannot lock ref 'refs/spindle/candidate/a/abc': unable to create directory for .git/refs/spindle/candidate/a/abc: No space left on device"), false},
		{"ref parent dir read-only fs is permanent", errors.New("git update-ref: exit status 128: fatal: update_ref failed for ref 'refs/spindle/candidate/a/abc': cannot lock ref 'refs/spindle/candidate/a/abc': unable to create directory for .git/refs/spindle/candidate/a/abc: Read-only file system"), false},
		{"packed-refs lock file exists", errors.New("git update-ref --stdin: exit status 128: fatal: Unable to create '/repo/.git/packed-refs.lock': File exists."), true},
		{"nonexistent object is permanent", errors.New("git update-ref: exit status 128: fatal: update_ref failed for ref 'refs/spindle/candidate/a/bad': trying to write ref with nonexistent object deadbeef"), false},
		{"bad ref name is permanent", errors.New("git update-ref: exit status 128: fatal: refusing to update ref with bad name 'refs/spindle/bad..ref'"), false},
		{"permission denied is permanent", errors.New("git update-ref: exit status 128: fatal: cannot lock ref 'refs/spindle/candidate/a/abc': Unable to create '/repo/.git/refs/spindle/candidate/a/abc.lock': Permission denied"), false},
		{"non-fast-forward is permanent", errors.New("! [rejected] main -> main (non-fast-forward)"), false},
	}
	for _, tc := range refLockCases {
		t.Run("refLock/"+tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isTransientRefLockErr(tc.err); got != tc.want {
				t.Errorf("isTransientRefLockErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestCandidateRefConcurrentDropAndUpdate(t *testing.T) {
	ctx := context.Background()
	s := newServer(t)
	c := s.clone()
	commits := []string{
		c.builder("a1", map[string]string{"x": "1"}),
		c.builder("a2", map[string]string{"x": "2"}),
		c.builder("a3", map[string]string{"x": "3"}),
	}

	t.Run("shared Trunk instance", func(t *testing.T) {
		var wg sync.WaitGroup
		errCh := make(chan error, 64)
		for g := range 8 {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := range 20 {
					sha := commits[(id+i)%len(commits)]
					if i%2 == 0 {
						if err := c.keep(ctx, "a", sha); err != nil {
							select {
							case errCh <- fmt.Errorf("keep(%s): %w", sha, err):
							default:
							}
							return
						}
					} else {
						if err := c.forget(ctx, "a"); err != nil {
							select {
							case errCh <- fmt.Errorf("forget: %w", err):
							default:
							}
							return
						}
					}
				}
			}(g)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Errorf("shared Trunk race failure: %v", err)
		}
		if err := c.forget(ctx, "a"); err != nil {
			t.Fatalf("final forget: %v", err)
		}
	})

	t.Run("independent Trunk instances contend on git lock files", func(t *testing.T) {
		// Opening distinct *Trunk handles on the same repo bypasses the
		// per-instance refMu so git's on-disk .lock retry path is hammered.
		const workers = 8
		trunks := make([]*Trunk, workers)
		for i := range workers {
			trunks[i] = s.open(c.dir).Trunk
		}
		var wg sync.WaitGroup
		errCh := make(chan error, 64)
		for g := range workers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				tr := trunks[id]
				for i := range 20 {
					sha := commits[(id+i)%len(commits)]
					if i%2 == 0 {
						if err := tr.keep(ctx, "a", sha); err != nil {
							select {
							case errCh <- fmt.Errorf("worker %d keep(%s): %w", id, sha, err):
							default:
							}
							return
						}
					} else {
						if err := tr.forget(ctx, "a"); err != nil {
							select {
							case errCh <- fmt.Errorf("worker %d forget: %w", id, err):
							default:
							}
							return
						}
					}
				}
			}(g)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Errorf("cross-instance race failure: %v", err)
		}
		if err := c.forget(ctx, "a"); err != nil {
			t.Fatalf("final forget: %v", err)
		}
	})

	t.Run("concurrent DeleteBranch on closed task", func(t *testing.T) {
		s2 := newServer(t)
		c2 := s2.clone()
		c2.add(draft("a"))
		one := c2.builder("a", map[string]string{"x": "1"})
		branch := CandidateBranch("a")
		if err := c2.PushBranch(ctx, branch, one); err != nil {
			t.Fatal(err)
		}
		c2.closeTask("a")
		if err := c2.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		const workers = 6
		trunks := make([]*Trunk, workers)
		for i := range workers {
			trunks[i] = s2.open(c2.dir).Trunk
		}
		var wg sync.WaitGroup
		errCh := make(chan error, workers)
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if err := trunks[idx].DeleteBranch(ctx, branch); err != nil {
					errCh <- fmt.Errorf("worker %d DeleteBranch: %w", idx, err)
				}
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Errorf("concurrent DeleteBranch failed: %v", err)
		}
		if left, err := c2.kept(ctx, "a"); err != nil || len(left) != 0 {
			t.Errorf("kept after concurrent DeleteBranch = %v, %v; want empty", left, err)
		}
	})
}

func TestTransientRetriesDeterministic(t *testing.T) {
	ctx := context.Background()

	t.Run("forget retries on ref lock File exists", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		sha := c.builder("a", map[string]string{"x": "1"})
		if err := c.keep(ctx, "a", sha); err != nil {
			t.Fatal(err)
		}
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `
if [ "$1" = "update-ref" ] && [ "$2" = "--stdin" ]; then
	echo call >> "$GIT_LOG"
	n=$(wc -l < "$GIT_LOG")
	if [ "$n" -le 2 ]; then
		echo "fatal: cannot lock ref 'refs/spindle/candidate/a/`+sha+`': Unable to create '/repo/.git/refs/spindle/candidate/a/`+sha+`.lock': File exists." >&2
		exit 128
	fi
fi
`)
		if err := c.forget(ctx, "a"); err != nil {
			t.Fatalf("forget failed after transient lock errors: %v", err)
		}
		data, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(lines(string(data))); got != 3 {
			t.Errorf("update-ref --stdin calls = %d, want 3", got)
		}
		if left, err := c.kept(ctx, "a"); err != nil || len(left) != 0 {
			t.Errorf("kept = %v, %v; want empty", left, err)
		}
	})

	t.Run("keep retries on ref lock File exists", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		sha := c.builder("a", map[string]string{"x": "1"})
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `
if [ "$1" = "update-ref" ] && [ "$2" != "--stdin" ]; then
	echo call >> "$GIT_LOG"
	n=$(wc -l < "$GIT_LOG")
	if [ "$n" -le 1 ]; then
		echo "fatal: update_ref failed for ref 'refs/spindle/candidate/a/`+sha+`': cannot lock ref 'refs/spindle/candidate/a/`+sha+`': Unable to create '/repo/.git/refs/spindle/candidate/a/`+sha+`.lock': File exists." >&2
		exit 128
	fi
fi
`)
		if err := c.keep(ctx, "a", sha); err != nil {
			t.Fatalf("keep failed after transient lock error: %v", err)
		}
		data, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(lines(string(data))); got != 2 {
			t.Errorf("update-ref calls = %d, want 2", got)
		}
	})

	t.Run("Fetch retries on bad object worktrees HEAD", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		want := s.clone().add(draft("a"))
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `
if [ "$1" = "fetch" ]; then
	echo call >> "$GIT_LOG"
	n=$(wc -l < "$GIT_LOG")
	if [ "$n" -le 2 ]; then
		echo "fatal: bad object worktrees/upkeep-g1-123/HEAD" >&2
		exit 128
	fi
fi
`)
		if err := c.Fetch(ctx); err != nil {
			t.Fatalf("Fetch failed after transient worktree HEAD error: %v", err)
		}
		if got := c.git("rev-parse", c.ref()); got != want {
			t.Errorf("fetched tip = %s, want %s", got, want)
		}
		data, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(lines(string(data))); got != 3 {
			t.Errorf("fetch calls = %d, want 3", got)
		}
	})
}

func TestNonTransientErrorsFailImmediately(t *testing.T) {
	ctx := context.Background()

	t.Run("keep with nonexistent object does not retry", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `if [ "$1" = "update-ref" ]; then echo call >> "$GIT_LOG"; fi`)
		badSHA := strings.Repeat("deadbeef", 5)
		if err := c.keep(ctx, "a", badSHA); err == nil {
			t.Fatal("expected error for nonexistent commit, got nil")
		}
		data, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(lines(string(data))); got != 1 {
			t.Errorf("update-ref calls = %d, want 1 (no retry on missing object)", got)
		}
	})

	t.Run("forget with permission denied does not retry", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		sha := c.builder("a", map[string]string{"x": "1"})
		if err := c.keep(ctx, "a", sha); err != nil {
			t.Fatal(err)
		}
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `
if [ "$1" = "update-ref" ] && [ "$2" = "--stdin" ]; then
	echo call >> "$GIT_LOG"
	echo "fatal: cannot lock ref 'refs/spindle/candidate/a/`+sha+`': Unable to create '/repo/.git/refs/spindle/candidate/a/`+sha+`.lock': Permission denied" >&2
	exit 128
fi
`)
		if err := c.forget(ctx, "a"); err == nil {
			t.Fatal("expected permission denied error, got nil")
		}
		data, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(lines(string(data))); got != 1 {
			t.Errorf("update-ref --stdin calls = %d, want 1 (no retry on permission denied)", got)
		}
	})

	t.Run("Fetch with bad non-worktree object does not retry", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `
if [ "$1" = "fetch" ]; then
	echo call >> "$GIT_LOG"
	echo "fatal: bad object deadbeefdeadbeef" >&2
	exit 128
fi
`)
		if err := c.Fetch(ctx); err == nil {
			t.Fatal("expected bad object error, got nil")
		}
		data, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(lines(string(data))); got != 1 {
			t.Errorf("fetch calls = %d, want 1 (no retry on permanent error)", got)
		}
	})

	t.Run("Fetch with missing remote repo does not retry", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		if err := os.Rename(s.dir, s.dir+".gone"); err != nil {
			t.Fatal(err)
		}
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `if [ "$1" = "fetch" ]; then echo call >> "$GIT_LOG"; fi`)
		if err := c.Fetch(ctx); !errors.Is(err, ErrNoAnswer) {
			t.Fatalf("err = %v, want ErrNoAnswer", err)
		}
		data, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(lines(string(data))); got != 1 {
			t.Errorf("fetch calls = %d, want 1 (no retry on missing remote)", got)
		}
	})

	t.Run("forget honors context cancellation during backoff", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		sha := c.builder("a", map[string]string{"x": "1"})
		if err := c.keep(ctx, "a", sha); err != nil {
			t.Fatal(err)
		}
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `
if [ "$1" = "update-ref" ] && [ "$2" = "--stdin" ]; then
	echo "fatal: cannot lock ref 'refs/spindle/candidate/a/`+sha+`': Unable to create '/repo/.git/refs/spindle/candidate/a/`+sha+`.lock': File exists." >&2
	echo call >> "$GIT_LOG"
	exit 128
fi
`)
		cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(2 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-cancelCtx.Done():
					return
				case <-ticker.C:
					if data, err := os.ReadFile(logFile); err == nil && len(lines(string(data))) >= 2 {
						time.Sleep(5 * time.Millisecond)
						cancel()
						return
					}
				}
			}
		}()
		err := c.forget(cancelCtx, "a")
		<-done
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		data, readErr := os.ReadFile(logFile)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if got := len(lines(string(data))); got < 1 || got >= fetchTries {
			t.Errorf("attempts = %d, want in [1, %d)", got, fetchTries)
		}
	})

	t.Run("Fetch permanent cannot lock ref errors do not retry or rewrite", func(t *testing.T) {
		cases := []struct {
			name   string
			stderr string
		}{
			{
				name:   "permission denied",
				stderr: "error: cannot lock ref 'refs/remotes/origin/release/2': Unable to create '/repo/.git/refs/remotes/origin/release/2.lock': Permission denied",
			},
			{
				name:   "ref directory-file conflict",
				stderr: "error: cannot lock ref 'refs/remotes/origin/release/2': 'refs/remotes/origin/release' exists; cannot create 'refs/remotes/origin/release/2'",
			},
			{
				name:   "read-only filesystem",
				stderr: "error: cannot lock ref 'refs/remotes/origin/release/2': Unable to create '/repo/.git/refs/remotes/origin/release/2.lock': Read-only file system",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				s := newServer(t)
				c := s.clone()
				logFile := filepath.Join(t.TempDir(), "log")
				t.Setenv("GIT_LOG", logFile)
				wrapGit(t, `
if [ "$1" = "fetch" ]; then
	echo call >> "$GIT_LOG"
	echo "`+tc.stderr+`" >&2
	exit 1
fi
`)
				err := c.Fetch(ctx)
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if strings.Contains(err.Error(), "delete the lock file") {
					t.Errorf("err = %v, should not rewrite permanent error into stale-lock guidance", err)
				}
				data, readErr := os.ReadFile(logFile)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if got := len(lines(string(data))); got != 1 {
					t.Errorf("fetch calls = %d, want 1 (no retry on permanent error)", got)
				}
			})
		}
	})

	t.Run("Fetch cancellation during backoff wraps ErrNoAnswer and ctx.Err", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		logFile := filepath.Join(t.TempDir(), "log")
		t.Setenv("GIT_LOG", logFile)
		wrapGit(t, `
if [ "$1" = "fetch" ]; then
	echo "fatal: bad object worktrees/upkeep-g1-123/HEAD" >&2
	echo call >> "$GIT_LOG"
	exit 128
fi
`)
		cancelCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(2 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-cancelCtx.Done():
					return
				case <-ticker.C:
					if data, err := os.ReadFile(logFile); err == nil && len(lines(string(data))) >= 2 {
						time.Sleep(5 * time.Millisecond)
						cancel()
						return
					}
				}
			}
		}()
		err := c.Fetch(cancelCtx)
		<-done
		if !errors.Is(err, ErrNoAnswer) || !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want errors.Is(ErrNoAnswer) and errors.Is(context.Canceled)", err)
		}
		data, readErr := os.ReadFile(logFile)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if got := len(lines(string(data))); got < 1 || got >= fetchTries {
			t.Errorf("attempts = %d, want in [1, %d)", got, fetchTries)
		}
	})

	t.Run("raw Trunk literal concurrent Fetch and acquireFetch cancellation", func(t *testing.T) {
		s := newServer(t)
		c := s.clone()
		// Construct a raw &Trunk{} literal without Open to exercise lazy fetchOnce init under -race.
		raw := &Trunk{Remote: c.Remote, Branch: c.Branch, repo: c.repo}
		var wg sync.WaitGroup
		errCh := make(chan error, 6)
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := raw.Fetch(ctx); err != nil {
					errCh <- err
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Errorf("concurrent raw &Trunk{} Fetch failed: %v", err)
		}

		// Hold fetchSem and verify a waiting acquireFetch cancels with ErrNoAnswer + context.Canceled.
		release, err := raw.acquireFetch(ctx)
		if err != nil {
			t.Fatalf("acquireFetch: %v", err)
		}
		defer release()

		waitCtx, cancel := context.WithCancel(context.Background())
		waitErr := make(chan error, 1)
		go func() {
			_, err := raw.acquireFetch(waitCtx)
			waitErr <- err
		}()
		time.Sleep(10 * time.Millisecond)
		cancel()
		gotErr := <-waitErr
		if !errors.Is(gotErr, ErrNoAnswer) || !errors.Is(gotErr, context.Canceled) {
			t.Fatalf("acquireFetch cancel err = %v, want ErrNoAnswer + context.Canceled", gotErr)
		}
	})
}
