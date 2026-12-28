package land

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/trunk"
)

// GitHub is the Server behind the gh command. NewGitHub makes one.
type GitHub struct {
	// Dir is where gh runs.
	Dir string
	// Repo is the repository as github.com/owner/name. Every command names it, or gh
	// would choose among the remotes of Dir.
	Repo string
}

var _ Server = GitHub{}

func (g GitHub) List(ctx context.Context, branch string) ([]PullRequest, error) {
	// Without a limit, gh lists 30, and those from forks count too.
	out, err := g.run(ctx, "", "list", "--state", "open", "--limit", "1000",
		"--json", "headRefOid,isCrossRepository,url", "--head", branch)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		HeadRefOid, URL   string
		IsCrossRepository bool
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("land: output of gh pr list: %w", err)
	}
	var open []PullRequest
	for _, r := range rows {
		if !r.IsCrossRepository {
			open = append(open, PullRequest{Commit: r.HeadRefOid, URL: r.URL})
		}
	}
	return open, nil
}

// GitHub refuses longer texts. The commit has the whole text.
const (
	maxTitle = 256
	maxBody  = 65536
)

func (g GitHub) Open(ctx context.Context, pr NewPullRequest) (string, error) {
	out, err := g.run(ctx, cut(pr.Body, maxBody, "\n\n(cut here; the message of the commit has the whole text)"),
		"create", "--base", pr.Base, "--head", pr.Branch, "--title", cut(pr.Title, maxTitle, "..."), "--body-file", "-")
	if err != nil {
		return "", err
	}
	// The address is the last line.
	url := strings.TrimSpace(out)
	url = url[strings.LastIndex(url, "\n")+1:]
	if !strings.HasPrefix(url, "https://") {
		return "", fmt.Errorf("land: gh pr create printed no address: %q", out)
	}
	return url, nil
}

// cut shortens s to max characters, with end as the last of them.
func cut(s string, max int, end string) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-len([]rune(end))]) + end
}

func (g GitHub) Close(ctx context.Context, url string) error {
	_, err := g.run(ctx, "", "close", url)
	return err
}

// ghNeedsLogin is the exit code of gh when nobody is logged in.
const ghNeedsLogin = 4

// run runs one of the gh pr commands.
func (g GitHub) run(ctx context.Context, input, command string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", append([]string{"pr", command, "--repo", g.Repo}, args...)...)
	cmd.Dir = g.Dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1")
	cmd.Stdin = strings.NewReader(input)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	words := strings.Join(strings.Fields(stderr.String()), " ")
	var exit *exec.ExitError
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return "", &trunk.RefusedError{Reason: "gh is not installed; install it from https://cli.github.com and run gh auth login"}
	case errors.As(err, &exit) && exit.ExitCode() == ghNeedsLogin:
		return "", &trunk.RefusedError{Reason: "gh is not logged in; run gh auth login"}
	case ctx.Err() == nil && answered(words):
		return "", &trunk.RefusedError{Reason: words}
	}
	return "", fmt.Errorf("%w: gh pr %s: %w: %s", trunk.ErrNoAnswer, command, err, words)
}

var (
	refusal = regexp.MustCompile(`GraphQL: |HTTP 4\d\d|already exists|known GitHub host`)
	// passing marks answers that a later try may change.
	passing = regexp.MustCompile(`(?i)HTTP 408|HTTP 429|rate limit|something went wrong|timed? ?out`)
)

// answered tells from the words of gh whether the server said no. gh has the
// same exit code for that and for a server that cannot be reached. Unknown
// words count as no answer, because trying again does no harm.
func answered(words string) bool { return refusal.MatchString(words) && !passing.MatchString(words) }
