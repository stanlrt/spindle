package land

import (
	"context"
	"net/url"
	"os/exec"
	"strings"

	"github.com/stanlrt/spindle/internal/trunk"
)

// NewGitHub returns the server of the repository that trunk is fetched from.
// Left to itself, gh prefers a remote called upstream. The error is a
// *trunk.SetupError when that repository is not on github.com.
func NewGitHub(ctx context.Context, t *trunk.Trunk) (GitHub, error) {
	address, err := t.Address(ctx)
	if err != nil {
		return GitHub{}, err
	}
	host, repo, ssh := splitAddress(address)
	if repo == "" || !onGitHub(host) && !(ssh && onGitHub(sshHost(ctx, host))) {
		return GitHub{}, &trunk.SetupError{
			Rule: "the remote " + t.Remote + " is not on github.com, so gh cannot open pull requests for it",
			Fix:  "give it the address of a GitHub repository: git remote set-url " + t.Remote + " https://github.com/<owner>/<name>.git",
		}
	}
	return GitHub{Dir: t.Dir(), Repo: "github.com/" + repo}, nil
}

func onGitHub(host string) bool {
	switch strings.ToLower(host) {
	case "github.com", "www.github.com", "ssh.github.com":
		return true
	}
	return false
}

// splitAddress takes the host and "owner/name" out of the address of a remote.
// They are empty when it has another form, such as the path of a folder.
func splitAddress(address string) (host, repo string, ssh bool) {
	var path string
	if u, err := url.Parse(address); err == nil && u.Host != "" {
		host, path, ssh = u.Hostname(), u.Path, strings.Contains(u.Scheme, "ssh")
	} else if before, after, ok := strings.Cut(address, ":"); ok && !strings.ContainsAny(before, `/\`) {
		// user@host:owner/name, the short form for ssh
		host, path, ssh = before[strings.LastIndex(before, "@")+1:], after, true
	}
	owner, name, ok := strings.Cut(strings.Trim(path, "/"), "/")
	name = strings.TrimSuffix(name, ".git")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return host, owner + "/" + name, ssh
}

// sshHost looks up a name that the ssh settings of the user give to a server,
// as people with several accounts do. It connects to nothing, and returns ""
// when ssh does not answer.
func sshHost(ctx context.Context, host string) string {
	out, _ := exec.CommandContext(ctx, "ssh", "-G", "--", host).Output()
	for line := range strings.Lines(string(out)) {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "hostname "); ok {
			return name
		}
	}
	return ""
}
