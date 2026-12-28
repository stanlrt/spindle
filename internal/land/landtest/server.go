// Package landtest plays a pull request server on top of a bare repository.
package landtest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/flock"
	"github.com/stanlrt/spindle/internal/land"
	"github.com/stanlrt/spindle/internal/trunk"
)

// Server is a pull request server whose data lies in a folder, so that a
// process that was killed and its successor see the same server.
type Server struct {
	Dir  string // a folder of its own
	Repo string // the bare repository
}

var _ land.Server = Server{}

// State is the state of a pull request.
type State string

// The states of a pull request.
const (
	Open   State = "open"
	Closed State = "closed"
	Merged State = "merged"
)

// Pull is a pull request with all that the server knows of it.
type Pull struct {
	land.NewPullRequest
	URL   string
	State State
	// Head is the commit at the end of the branch, and Listed the one before it.
	Head, Listed string
	// Late marks a closed pull request that List still shows.
	Late bool
	// Fork marks a pull request from a branch of another repository.
	Fork bool
}

// SetDown makes the server answer nothing, or lets it answer again.
func (s Server) SetDown(down bool) error {
	if down {
		return os.WriteFile(s.down(), nil, 0o644)
	}
	return os.Remove(s.down())
}

func (s Server) down() string { return filepath.Join(s.Dir, "down") }

// Pulls returns all pull requests, the oldest first.
func (s Server) Pulls() ([]Pull, error) {
	var out []Pull
	err := s.change(func(pulls []Pull) ([]Pull, error) { out = slices.Clone(pulls); return pulls, nil })
	return out, err
}

// List implements land.Server. A real server lags behind a push for a moment.
// This one never catches up: after a push, it lists the commit before. The
// newest pull request comes first.
func (s Server) List(ctx context.Context, branch string) ([]land.PullRequest, error) {
	if err := s.up(ctx); err != nil {
		return nil, err
	}
	pulls, err := s.Pulls()
	var out []land.PullRequest
	for _, p := range pulls {
		if (p.State == Open || p.Late) && !p.Fork && p.Branch == branch {
			out = append(out, land.PullRequest{Commit: p.Listed, URL: p.URL, Title: p.Title, Body: p.Body})
		}
	}
	slices.Reverse(out)
	return out, err
}

// tooLong is the refusal of a title or text above the limits of GitHub, or nil.
func tooLong(title, body string) error {
	if len([]rune(title)) > 256 || len([]rune(body)) > 65536 {
		return &trunk.RefusedError{Reason: "the title or the text is too long"}
	}
	return nil
}

// Open implements land.Server. Like a real server, it refuses a branch that is
// not there and a second pull request from the same branch. Both may be the
// server lagging behind, so a later try may succeed.
func (s Server) Open(ctx context.Context, pr land.NewPullRequest) (string, error) {
	if err := s.up(ctx); err != nil {
		return "", err
	}
	if err := tooLong(pr.Title, pr.Body); err != nil {
		return "", err
	}
	return s.open(Pull{NewPullRequest: pr})
}

// OpenFork opens the pull request of a stranger, whose branch lies elsewhere.
func (s Server) OpenFork(pr land.NewPullRequest) (string, error) {
	return s.open(Pull{NewPullRequest: pr, Fork: true})
}

func (s Server) open(p Pull) (string, error) {
	p.State = Open
	err := s.change(func(pulls []Pull) ([]Pull, error) {
		if !p.Fork && (s.tip(p.Branch) == "" || s.tip(p.Base) == "") {
			return nil, fmt.Errorf("%w: the head must be a branch", trunk.ErrNoAnswer)
		}
		if slices.ContainsFunc(pulls, func(q Pull) bool { return q.State == Open && q.Branch == p.Branch && q.Fork == p.Fork }) {
			return nil, fmt.Errorf("%w: a pull request for this branch already exists", trunk.ErrNoAnswer)
		}
		if !p.Fork {
			p.Head = s.tip(p.Branch)
			p.Listed = p.Head
		}
		p.URL = fmt.Sprintf("https://pulls.example/%d", len(pulls)+1)
		return append(pulls, p), nil
	})
	return p.URL, err
}

// Edit implements land.Server. Like a real server, it also takes a new text for
// a pull request that is closed or merged.
func (s Server) Edit(ctx context.Context, url, title, body string) (open bool, err error) {
	if err := cmp.Or(s.up(ctx), tooLong(title, body)); err != nil {
		return false, err
	}
	err = s.settle(url, func(p *Pull) error {
		p.Title, p.Body = title, body
		open = p.State == Open
		return nil
	})
	return open, err
}

// CloseLate is a person who closes the pull request, which List still shows.
func (s Server) CloseLate(url string) error {
	return s.settle(url, func(p *Pull) error {
		p.State, p.Late = Closed, true
		return nil
	})
}

// Close implements land.Server.
func (s Server) Close(ctx context.Context, url string) error {
	if err := s.up(ctx); err != nil {
		return err
	}
	return s.settle(url, func(p *Pull) error {
		if p.State == Merged {
			return land.ErrMerged
		}
		p.State = Closed
		return nil
	})
}

// Merge is a person who merges the pull request. It fails on a conflict.
func (s Server) Merge(url string) error {
	return s.settle(url, func(p *Pull) error {
		if p.State != Open {
			return fmt.Errorf("landtest: %s is %s", url, p.State)
		}
		base, head := s.tip(p.Base), s.tip(p.Branch)
		tree, err := s.git("merge-tree", "--write-tree", "--no-messages", base, head)
		if err != nil {
			return fmt.Errorf("landtest: merge %s: %w", url, err)
		}
		commit, err := s.git("commit-tree", tree, "-p", base, "-p", head, "-m", "Merge "+p.Title)
		if err != nil {
			return err
		}
		p.State = Merged
		_, err = s.git("update-ref", "refs/heads/"+p.Base, commit, base)
		return err
	})
}

func (s Server) settle(url string, change func(*Pull) error) error {
	return s.change(func(pulls []Pull) ([]Pull, error) {
		i := slices.IndexFunc(pulls, func(p Pull) bool { return p.URL == url })
		if i < 0 {
			return nil, &trunk.RefusedError{Reason: "no pull request " + url}
		}
		return pulls, change(&pulls[i])
	})
}

func (s Server) up(ctx context.Context) error {
	if _, err := os.Stat(s.down()); err == nil || ctx.Err() != nil {
		return fmt.Errorf("%w: the server is down", trunk.ErrNoAnswer)
	}
	return nil
}

// change reads the pull requests, closes those whose branch is gone, as a real
// server does, notes pushes and stores what f makes of them.
func (s Server) change(f func([]Pull) ([]Pull, error)) error {
	unlock, err := flock.Lock(filepath.Join(s.Dir, "lock"), 30*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	file := filepath.Join(s.Dir, "pulls.json")
	var pulls []Pull
	switch data, err := os.ReadFile(file); {
	case err == nil:
		if err := json.Unmarshal(data, &pulls); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	for i := range pulls {
		p := &pulls[i]
		if p.State != Open || p.Fork {
			continue
		}
		switch tip := s.tip(p.Branch); tip {
		case p.Head:
		case "":
			p.State = Closed
		default:
			p.Listed, p.Head = p.Head, tip
		}
	}
	if pulls, err = f(pulls); err != nil {
		return err
	}
	data, err := json.MarshalIndent(pulls, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.Dir, filepath.Base(file), data, 0o644)
}

// tip returns the commit of a branch, or "".
func (s Server) tip(branch string) string {
	commit, err := s.git("rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return ""
	}
	return commit
}

func (s Server) git(args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", s.Repo}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}
