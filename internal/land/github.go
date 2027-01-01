package land

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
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
	out, err := g.pr(ctx, "", "list", "--state", "open", "--limit", "1000",
		"--json", "headRefOid,isCrossRepository,url,title,body", "--head", branch)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		HeadRefOid, URL, Title, Body string
		IsCrossRepository            bool
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("land: output of gh pr list: %w", err)
	}
	var open []PullRequest
	for _, r := range rows {
		if !r.IsCrossRepository {
			open = append(open, PullRequest{Commit: r.HeadRefOid, URL: r.URL, Title: r.Title, Body: r.Body})
		}
	}
	return open, nil
}

// ListMany fetches open non-fork pull requests for several branches in a single
// GraphQL query per batch, avoiding O(N) gh subprocesses while staying
// independent of unrelated open pull requests.
func (g GitHub) ListMany(ctx context.Context, branches []string) (map[string][]PullRequest, error) {
	out := make(map[string][]PullRequest, len(branches))
	if len(branches) == 0 {
		return out, nil
	}
	parts := strings.Split(g.Repo, "/")
	if len(parts) != 3 {
		// Fall back to per-branch List if Repo is not host/owner/name.
		for _, br := range branches {
			prs, err := g.List(ctx, br)
			if err != nil {
				return nil, err
			}
			out[br] = prs
		}
		return out, nil
	}
	host, owner, name := parts[0], parts[1], parts[2]
	sorted := slices.Clone(branches)
	slices.Sort(sorted)
	const chunkSize = 50
	for start := 0; start < len(sorted); start += chunkSize {
		chunk := sorted[start:min(start+chunkSize, len(sorted))]
		var q strings.Builder
		q.WriteString("query($owner:String!,$name:String!")
		for i := range chunk {
			fmt.Fprintf(&q, ",$b%d:String!", i)
		}
		q.WriteString("){repository(owner:$owner,name:$name){")
		for i := range chunk {
			fmt.Fprintf(&q, "p%d:pullRequests(states:OPEN,headRefName:$b%d,first:100){nodes{headRefOid isCrossRepository url title body}}", i, i)
		}
		q.WriteString("}}")
		args := []string{"api", "graphql", "--hostname", host, "-f", "query=" + q.String(), "-f", "owner=" + owner, "-f", "name=" + name}
		for i, br := range chunk {
			args = append(args, "-f", fmt.Sprintf("b%d=%s", i, br))
		}
		raw, err := g.run(ctx, "", args...)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Data struct {
				Repository map[string]struct {
					Nodes []struct {
						HeadRefOid        string `json:"headRefOid"`
						IsCrossRepository bool   `json:"isCrossRepository"`
						URL               string `json:"url"`
						Title             string `json:"title"`
						Body              string `json:"body"`
					} `json:"nodes"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil {
			return nil, fmt.Errorf("land: output of gh api graphql: %w", err)
		}
		for i, br := range chunk {
			alias := fmt.Sprintf("p%d", i)
			for _, n := range resp.Data.Repository[alias].Nodes {
				if !n.IsCrossRepository {
					out[br] = append(out[br], PullRequest{Commit: n.HeadRefOid, URL: n.URL, Title: n.Title, Body: n.Body})
				}
			}
		}
	}
	return out, nil
}

func (g GitHub) Open(ctx context.Context, pr NewPullRequest) (string, error) {
	out, err := g.pr(ctx, pr.Body, "create", "--base", pr.Base, "--head", pr.Branch, "--title", pr.Title, "--body-file", "-")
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

// Edit makes one plain request, which touches nothing but the title and the text.
// GitHub also takes it for a pull request that is closed, and answers with the
// state.
func (g GitHub) Edit(ctx context.Context, address, title, body string) (bool, error) {
	input, err := json.Marshal(map[string]string{"title": title, "body": body})
	if err != nil {
		return false, err
	}
	u, err := url.Parse(address)
	if err != nil {
		return false, fmt.Errorf("land: address of a pull request: %w", err)
	}
	repo, number := path.Split(u.Path) // "/owner/name/pull/" and the number
	out, err := g.run(ctx, string(input), "api", "repos"+strings.TrimSuffix(repo, "/pull/")+"/pulls/"+number,
		"--hostname", u.Host, "--method", "PATCH", "--input", "-")
	if err != nil {
		return false, err
	}
	var answer struct{ State string }
	if err := json.Unmarshal([]byte(out), &answer); err != nil || answer.State == "" {
		return false, fmt.Errorf("land: answer to the edit of %s has no state: %q", address, out)
	}
	return answer.State == "open", nil
}

func (g GitHub) Close(ctx context.Context, url string) error {
	_, err := g.pr(ctx, "", "close", url)
	return err
}

// ghNeedsLogin is the exit code of gh when nobody is logged in.
const ghNeedsLogin = 4

// pr runs one of the gh pr commands.
func (g GitHub) pr(ctx context.Context, input, command string, args ...string) (string, error) {
	return g.run(ctx, input, append([]string{"pr", command, "--repo", g.Repo}, args...)...)
}

func (g GitHub) run(ctx context.Context, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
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
	case ctx.Err() == nil && strings.HasSuffix(words, alreadyMerged):
		return "", ErrMerged
	case ctx.Err() == nil && answered(words):
		return "", &trunk.RefusedError{Reason: words}
	}
	return "", fmt.Errorf("%w: gh %s: %w: %s", trunk.ErrNoAnswer, strings.Join(args[:2], " "), err, words)
}

// alreadyMerged ends the words of gh about a pull request that it cannot close.
// The title stands before them.
const alreadyMerged = "can't be closed because it was already merged"

var (
	refusal = regexp.MustCompile(`GraphQL: |HTTP 4\d\d|known GitHub host`)
	// passing marks answers that a later try may change. The last line has those
	// of a server that lags behind: it does not know the branch that was just
	// pushed, or knows a pull request that it did not list.
	passing = regexp.MustCompile(`(?i)HTTP 408|HTTP 429|rate limit|too quickly|something went wrong|timed? ?out|` +
		`Head ref must be a branch|pull request .*already exists`)
	branchName = regexp.MustCompile(`(?:` + regexp.QuoteMeta(trunk.CandidateBranch("")) + `|` + regexp.QuoteMeta(trunk.GroupCandidateBranch("")) + `)\S*`)
)

// answered tells from the words of gh whether the server said no for good. gh
// has the same exit code for that and for a server that cannot be reached.
// Unknown words count as no answer, because trying again does no harm. The name
// of a branch is not among the words: a task may be called "timeout".
func answered(words string) bool {
	words = branchName.ReplaceAllString(words, "")
	return refusal.MatchString(words) && !passing.MatchString(words)
}
