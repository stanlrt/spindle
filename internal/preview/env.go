// Package preview serves, verifies, and exposes interactive HTML mockup
// directories over local loopback or verified HTTPS tunnels.
package preview

import (
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
)

// Mode is the resolved serving mode for a preview session.
type Mode string

const (
	// ModeLocal serves strictly on 127.0.0.1 for a local desktop session.
	ModeLocal Mode = "local"
	// ModeRemote exposes the local server through a verified HTTPS tunnel.
	ModeRemote Mode = "remote"
	// ModeSSHForward keeps the local server running and prints an ssh -L command
	// when all remote transports are unavailable or fail verification.
	ModeSSHForward Mode = "ssh-forward"
)

var reValidSSHHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// DetectMode infers whether the current environment should serve locally or
// through a remote HTTPS tunnel based on OS and environment variables.
func DetectMode(goos string, lookup func(string) (string, bool)) Mode {
	nonEmpty := func(key string) bool {
		if lookup == nil {
			return false
		}
		v, ok := lookup(key)
		return ok && strings.TrimSpace(v) != ""
	}

	// Explicit SSH session markers.
	if nonEmpty("SSH_CONNECTION") || nonEmpty("SSH_CLIENT") || nonEmpty("SSH_TTY") {
		return ModeRemote
	}

	// Container / cloud workspace markers.
	if nonEmpty("REMOTE_CONTAINERS") || nonEmpty("CODESPACES") || nonEmpty("KUBERNETES_SERVICE_HOST") {
		return ModeRemote
	}

	// Headless Linux (no X11 or Wayland display).
	if goos == "linux" && !nonEmpty("DISPLAY") && !nonEmpty("WAYLAND_DISPLAY") {
		return ModeRemote
	}

	return ModeLocal
}

// ResolveMode applies explicit --local / --remote flag overrides on top of
// DetectMode, rejecting conflicting flags.
func ResolveMode(forceLocal, forceRemote bool, goos string, lookup func(string) (string, bool)) (Mode, error) {
	if forceLocal && forceRemote {
		return "", errors.New("--local and --remote cannot both be specified")
	}
	if forceLocal {
		return ModeLocal, nil
	}
	if forceRemote {
		return ModeRemote, nil
	}
	return DetectMode(goos, lookup), nil
}

// SSHForwardCommand returns an explicit ssh local port-forward command for the
// given local port and host name. Invalid or unsafe hostnames fall back to
// "<host>".
func SSHForwardCommand(port int, host string) string {
	host = strings.TrimSpace(host)
	if !reValidSSHHost.MatchString(host) {
		host = "<host>"
	}
	return fmt.Sprintf("ssh -L %d:127.0.0.1:%d %s", port, port, host)
}

func validateBrowserURL(targetURL string) error {
	if targetURL == "" {
		return errors.New("browser URL is empty")
	}
	for i := 0; i < len(targetURL); i++ {
		if targetURL[i] <= 0x20 || targetURL[i] == 0x7f {
			return fmt.Errorf("browser URL %q contains whitespace or control characters", targetURL)
		}
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return fmt.Errorf("invalid browser URL %q: %w", targetURL, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("browser URL %q must use http or https scheme with a non-empty host", targetURL)
	}
	return nil
}

// OpenBrowser launches targetURL in the default OS browser without blocking
// and reaps the launcher process asynchronously.
func OpenBrowser(goos, targetURL string) error {
	if err := validateBrowserURL(targetURL); err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch goos {
	case "darwin":
		cmd = exec.Command("open", targetURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}
