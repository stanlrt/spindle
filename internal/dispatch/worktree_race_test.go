package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/testutil"
	"github.com/stanlrt/spindle/internal/trunk"
)

func TestIsTransientWorktreeListErr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil",
			err:  nil,
			want: false,
		},
		{
			name: "missing commondir mid-add/remove",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: failed to read /tmp/repo/.git/worktrees/t004/commondir: No such file or directory"),
			want: true,
		},
		{
			name: "empty commondir mid-create",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: failed to read .git/worktrees/wt-0-12/commondir: Success"),
			want: true,
		},
		{
			name: "missing gitdir under worktrees",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: failed to read /tmp/repo/.git/worktrees/t004/gitdir: No such file or directory"),
			want: true,
		},
		{
			name: "invalid worktrees dir path mid-remove",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: Invalid path '/tmp/repo/.git/worktrees': No such file or directory"),
			want: true,
		},
		{
			name: "bad object worktrees HEAD",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: bad object worktrees/upkeep-g1-123/HEAD"),
			want: true,
		},
		{
			name: "ref lock file exists",
			err:  errors.New("git worktree list: exit status 128: fatal: cannot lock ref 'refs/heads/x': Unable to create '/repo/.git/refs/heads/x.lock': File exists."),
			want: true,
		},
		{
			name: "permission denied on commondir is permanent",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: failed to read /tmp/repo/.git/worktrees/t004/commondir: Permission denied"),
			want: false,
		},
		{
			name: "not a git repository is permanent",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: not a git repository (or any of the parent directories): .git"),
			want: false,
		},
		{
			name: "bad non-worktree object is permanent",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: bad object deadbeef"),
			want: false,
		},
		{
			name: "permission denied on lock is permanent",
			err:  errors.New("git update-ref: exit status 128: fatal: cannot lock ref 'refs/heads/x': Unable to create '/repo/.git/refs/heads/x.lock': Permission denied"),
			want: false,
		},
		{
			name: "unrelated parent dir named worktrees on failed to read is permanent",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: failed to read /srv/worktrees/myrepo/.git/HEAD: No such file or directory"),
			want: false,
		},
		{
			name: "unrelated parent dir named worktrees on Invalid path is permanent",
			err:  errors.New("git worktree list --porcelain -z: exit status 128: fatal: Invalid path '/srv/worktrees/myrepo': No such file or directory"),
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isTransientWorktreeListErr(tc.err); got != tc.want {
				t.Errorf("isTransientWorktreeListErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestWorktreeListAndFetchConcurrentAddRemove(t *testing.T) {
	testutil.GitEnv(t)

	base := t.TempDir()
	remote := filepath.Join(base, "remote.git")
	seed := filepath.Join(base, "seed")
	cloneDir := filepath.Join(base, "repo")
	wtRoot := filepath.Join(base, "worktrees")
	if err := os.MkdirAll(wtRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	testutil.RunGit(t, base, "init", "-q", "--bare", "-b", "main", remote)
	testutil.RunGit(t, base, "init", "-q", "-b", "main", seed)
	testutil.RunGit(t, seed, "commit", "-q", "--allow-empty", "-m", "init")
	testutil.RunGit(t, seed, "remote", "add", "origin", remote)
	testutil.RunGit(t, seed, "push", "-q", "origin", "main")
	testutil.RunGit(t, base, "clone", "-q", remote, cloneDir)

	repo, err := gitx.Open(cloneDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tr, err := trunk.Open(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	recordErr := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}

	// Continuously push new commits to the remote so concurrent Fetch calls run
	// real pack/connectivity checks against .git/worktrees/*/HEAD.
	var churnWG sync.WaitGroup
	churnWG.Add(1)
	go func() {
		defer churnWG.Done()
		seedRepo := &gitx.Repo{Root: seed}
		for i := range 12 {
			if _, err := seedRepo.Git(ctx, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("c%d", i)); err != nil {
				recordErr(fmt.Errorf("seed commit %d: %w", i, err))
				return
			}
			if _, err := seedRepo.Git(ctx, "push", "-q", "origin", "main"); err != nil {
				recordErr(fmt.Errorf("seed push %d: %w", i, err))
				return
			}
		}
	}()

	// Hammer git worktree add + remove from multiple goroutines concurrently.
	// Raw `git worktree add`/`remove` calls themselves can collide with another
	// worker's add/remove in git 2.43, so retry transient git errors on the
	// churn side while strictly asserting 0 errors from listWorktrees & Fetch.
	runChurnGit := func(cleanupDir string, args ...string) error {
		for try := 1; ; try++ {
			_, err := repo.Run(ctx, []string{"LC_ALL=C"}, args...)
			if err == nil || !isTransientWorktreeListErr(err) || try >= worktreeListTries {
				return err
			}
			if cleanupDir != "" {
				_ = os.RemoveAll(cleanupDir)
			}
			if waitErr := worktreeRetryWait(ctx, try); waitErr != nil {
				return waitErr
			}
		}
	}
	const wtWorkers = 4
	const wtCycles = 18
	for w := range wtWorkers {
		churnWG.Add(1)
		go func(worker int) {
			defer churnWG.Done()
			for i := range wtCycles {
				dir := filepath.Join(wtRoot, fmt.Sprintf("wt-%d-%d", worker, i))
				if err := runChurnGit(dir, "worktree", "add", "--quiet", "--detach", dir, "HEAD"); err != nil {
					recordErr(fmt.Errorf("worktree add %s: %w", dir, err))
					return
				}
				if err := runChurnGit("", "worktree", "remove", "--force", dir); err != nil {
					recordErr(fmt.Errorf("worktree remove %s: %w", dir, err))
					return
				}
			}
		}(w)
	}

	var listCalls, fetchCalls atomic.Int64

	// Concurrent listWorktrees readers.
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				trees, err := listWorktrees(ctx, repo)
				if err != nil {
					recordErr(fmt.Errorf("listWorktrees: %w", err))
					return
				}
				if len(trees) == 0 {
					recordErr(errors.New("listWorktrees returned empty slice"))
					return
				}
				listCalls.Add(1)
			}
		}()
	}

	// Concurrent trunk.Fetch callers.
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				if err := tr.Fetch(ctx); err != nil {
					recordErr(fmt.Errorf("trunk.Fetch: %w", err))
					return
				}
				fetchCalls.Add(1)
			}
		}()
	}

	churnWG.Wait()
	stop.Store(true)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent race failure: %v", err)
	}
	if listCalls.Load() == 0 || fetchCalls.Load() == 0 {
		t.Errorf("expected concurrent calls, got list=%d fetch=%d", listCalls.Load(), fetchCalls.Load())
	}
}

func wrapGitForDispatchTest(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell wrapper for git")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logFile := filepath.Join(dir, "git.log")
	wrapper := "#!/bin/sh\n" + script + "\nexec \"$REAL_GIT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("GIT_TEST_LOG", logFile)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logFile
}

func countLogLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	s := strings.TrimSpace(string(data))
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}

func TestWorktreeListRetriesTransientErrors(t *testing.T) {
	testutil.GitEnv(t)
	repoDir := t.TempDir()
	testutil.RunGit(t, repoDir, "init", "-q", "-b", "main")
	testutil.RunGit(t, repoDir, "commit", "-q", "--allow-empty", "-m", "init")
	repo, err := gitx.Open(repoDir)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("retries missing commondir", func(t *testing.T) {
		logFile := wrapGitForDispatchTest(t, `
if [ "$1" = "worktree" ] && [ "$2" = "list" ]; then
	echo call >> "$GIT_TEST_LOG"
	n=$(wc -l < "$GIT_TEST_LOG")
	if [ "$n" -le 2 ]; then
		echo "fatal: failed to read /repo/.git/worktrees/t004/commondir: No such file or directory" >&2
		exit 128
	fi
fi
`)
		trees, err := listWorktrees(context.Background(), repo)
		if err != nil {
			t.Fatalf("listWorktrees failed after transient errors: %v", err)
		}
		if len(trees) != 1 {
			t.Fatalf("len(trees) = %d, want 1", len(trees))
		}
		if got := countLogLines(t, logFile); got != 3 {
			t.Errorf("git worktree list invocations = %d, want 3", got)
		}
	})

	t.Run("honors context cancellation during backoff", func(t *testing.T) {
		logFile := wrapGitForDispatchTest(t, `
if [ "$1" = "worktree" ] && [ "$2" = "list" ]; then
	echo "fatal: failed to read /repo/.git/worktrees/t004/commondir: No such file or directory" >&2
	echo call >> "$GIT_TEST_LOG"
	exit 128
fi
`)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(2 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if countLogLines(t, logFile) >= 2 {
						time.Sleep(5 * time.Millisecond)
						cancel()
						return
					}
				}
			}
		}()
		_, err := listWorktrees(ctx, repo)
		<-done
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if got := countLogLines(t, logFile); got < 1 || got >= worktreeListTries {
			t.Errorf("attempts = %d, want in [1, %d)", got, worktreeListTries)
		}
	})
}

func TestWorktreeListNonTransientFailsImmediately(t *testing.T) {
	testutil.GitEnv(t)

	t.Run("non-existent repo", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		repo := &gitx.Repo{Root: missing}
		if _, err := listWorktrees(context.Background(), repo); err == nil {
			t.Fatal("expected error for non-existent repo, got nil")
		}
	})

	t.Run("non-git directory fails on first try", func(t *testing.T) {
		nonGitDir := t.TempDir()
		repo := &gitx.Repo{Root: nonGitDir}
		logFile := wrapGitForDispatchTest(t, `
if [ "$1" = "worktree" ] && [ "$2" = "list" ]; then
	echo call >> "$GIT_TEST_LOG"
fi
`)
		if _, err := listWorktrees(context.Background(), repo); err == nil {
			t.Fatal("expected error for non-git directory, got nil")
		}
		if got := countLogLines(t, logFile); got != 1 {
			t.Errorf("git invocations = %d, want 1 (no retry on non-git dir)", got)
		}
	})

	t.Run("permission denied fails on first try", func(t *testing.T) {
		repoDir := t.TempDir()
		testutil.RunGit(t, repoDir, "init", "-q", "-b", "main")
		repo, err := gitx.Open(repoDir)
		if err != nil {
			t.Fatal(err)
		}
		logFile := wrapGitForDispatchTest(t, `
if [ "$1" = "worktree" ] && [ "$2" = "list" ]; then
	echo call >> "$GIT_TEST_LOG"
	echo "fatal: failed to read /repo/.git/worktrees/t004/commondir: Permission denied" >&2
	exit 128
fi
`)
		if _, err := listWorktrees(context.Background(), repo); err == nil {
			t.Fatal("expected permission denied error, got nil")
		}
		if got := countLogLines(t, logFile); got != 1 {
			t.Errorf("git invocations = %d, want 1 (no retry on permanent error)", got)
		}
	})
}
