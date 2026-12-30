// Package runbind ties a run to the process that owns it, so a session that
// moved to another checkout still finds the run it started. A binding is a
// small file in a host-wide dir, named by the owner's pid and start token.
package runbind

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/state"
	"github.com/stanlrt/spindle/internal/workspace"
)

// BindDir returns the dir that holds the bindings. The default is
// <workspace.HostDir()>/owners, created with mode 0700. In a test binary the
// default returns "" and nothing is bound, read or removed; tests that bind
// replace BindDir with a function that returns a temp dir.
var BindDir = defaultBindDir

// owner names the caller's owner. Tests replace it to run without one.
var owner = func() (pid int, start string) {
	return (&jobs.Options{OwnerEnv: OwnerEnv()}).Owner()
}

func defaultBindDir() (string, error) {
	if testing.Testing() {
		return "", nil
	}
	host, err := workspace.HostDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(host, "owners")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("runbind: create %s: %w", dir, err)
	}
	if err := checkOwnersDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// binding is the content of one binding file.
type binding struct {
	Root   string `json:"root"`
	RunDir string `json:"run_dir"`
}

// tmpMark is state's temp-file marker, which readers skip.
const tmpMark = state.TempMark

// bindName names the binding of the owner pid with start token start. It is
// empty when the token cannot be one path element.
func bindName(pid int, start string) string {
	if start == "" || strings.ContainsAny(start, `/\`) || strings.Contains(start, tmpMark) {
		return ""
	}
	return strconv.Itoa(pid) + "-" + start
}

// parseName splits a binding file name into the owner pid and start token.
func parseName(name string) (pid int, start string, ok bool) {
	if strings.Contains(name, tmpMark) {
		return 0, "", false
	}
	p, start, found := strings.Cut(name, "-")
	if !found || start == "" {
		return 0, "", false
	}
	pid, err := strconv.Atoi(p)
	if err != nil || pid <= 0 {
		return 0, "", false
	}
	return pid, start, true
}

// Bind binds the caller's owner to the run in runDir under the worktree
// root. With no owner, or no bind dir, it does nothing.
func Bind(root, runDir string) error {
	dir, err := BindDir()
	if err != nil {
		return err
	}
	if dir == "" {
		return nil
	}
	pid, start := owner()
	if pid == 0 {
		return nil
	}
	name := bindName(pid, start)
	if name == "" {
		return nil
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("runbind: %w", err)
	}
	runAbs, err := filepath.Abs(runDir)
	if err != nil {
		return fmt.Errorf("runbind: %w", err)
	}
	b, err := json.Marshal(binding{Root: rootAbs, RunDir: runAbs})
	if err != nil {
		return fmt.Errorf("runbind: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("runbind: create %s: %w", dir, err)
	}
	return state.WriteFileAtomicMode(dir, name, append(b, '\n'), 0o600)
}

// Unbind removes every binding that points at runDir.
func Unbind(runDir string) error {
	dir, err := BindDir()
	if err != nil || dir == "" {
		return err
	}
	want, err := filepath.Abs(runDir)
	if err != nil {
		return fmt.Errorf("runbind: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("runbind: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if _, _, ok := parseName(e.Name()); !ok {
			continue
		}
		path := filepath.Join(dir, e.Name())
		raw, b, ok := read(path)
		if ok && b.RunDir == want {
			errs = append(errs, removeIf(path, raw))
		}
	}
	return errors.Join(errs...)
}

// read loads a binding file. ok is false when it is missing or malformed.
func read(path string) (raw []byte, b binding, ok bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, b, false
	}
	if json.Unmarshal(raw, &b) != nil || b.Root == "" || b.RunDir == "" {
		return raw, b, false
	}
	return raw, b, true
}

// removeIf removes path only while it still holds raw, so a binding that a
// concurrent Bind just rewrote is not lost.
func removeIf(path string, raw []byte) error {
	cur, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !bytes.Equal(cur, raw) {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// active reports whether the run in runDir exists and has not finished.
func active(runDir string) bool {
	rs, err := (&state.Store{Dir: runDir}).Load()
	return err == nil && rs.Finished == nil
}

// Find returns the worktree root of the run that cwd should drive. The run of
// cwd's own repo wins when it has not finished. Otherwise the caller's own
// binding is used when its run still exists and has not finished; an invalid
// binding is removed. Bindings whose owner is dead are removed on every call.
// ok can be true with a non-nil err: the err is then a sweep error and root
// is valid.
func Find(cwd string) (root string, ok bool, err error) {
	sweepErr := sweep()
	if repo, oerr := gitx.Open(cwd); oerr == nil {
		if dir, has, cerr := workspace.CurrentRunDir(repo.Root); cerr == nil && has && active(dir) {
			return repo.Root, true, sweepErr
		}
	}
	dir, err := BindDir()
	if err != nil || dir == "" {
		return "", false, err
	}
	pid, start := owner()
	name := bindName(pid, start)
	if pid == 0 || name == "" {
		return "", false, sweepErr
	}
	path := filepath.Join(dir, name)
	raw, b, valid := read(path)
	if raw == nil {
		return "", false, sweepErr
	}
	if valid && active(b.RunDir) {
		return b.Root, true, sweepErr
	}
	return "", false, errors.Join(sweepErr, removeIf(path, raw))
}

// sweep removes the bindings whose owner is gone, or whose pid now has
// another start token.
func sweep() error {
	dir, err := BindDir()
	if err != nil || dir == "" {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("runbind: %w", err)
	}
	var errs []error
	for _, e := range entries {
		pid, start, ok := parseName(e.Name())
		if !ok || jobs.PIDAlive(pid, start) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
