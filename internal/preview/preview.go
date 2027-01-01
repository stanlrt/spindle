package preview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"
)

// DefaultIdleTimeout is the default idle auto-shutdown duration.
const DefaultIdleTimeout = 30 * time.Minute

// UsageError indicates invalid CLI arguments or conflicting flags (exit code 2).
type UsageError struct {
	Err error
}

func (u *UsageError) Error() string { return u.Err.Error() }
func (u *UsageError) Unwrap() error { return u.Err }

// Options configures a preview session.
type Options struct {
	Dir                string
	ForceLocal         bool
	ForceRemote        bool
	Open               bool
	URLCmd             string
	IdleTimeout        time.Duration
	DisableIdleTimeout bool
	VerifyTimeout      time.Duration
	JSON               bool

	// Injectable dependencies for deterministic tests (nil uses real defaults).
	GOOS          string
	LookupEnv     func(string) (string, bool)
	LookPath      func(string) (string, bool)
	Hostname      func() (string, error)
	Transports    []Transport
	VerifyClient  *http.Client
	VerifyBackoff time.Duration
	OpenBrowser   func(goos, url string) error
	OnReady       func(Result)
}

// Result is the verified preview metadata printed once the preview is ready.
type Result struct {
	Mode       Mode     `json:"mode"`
	BaseURL    string   `json:"base_url"`
	Files      []string `json:"files"`
	URLs       []string `json:"urls"`
	Transport  string   `json:"transport,omitempty"`
	SSHCommand string   `json:"ssh_command,omitempty"`
}

// Run validates opts.Dir, starts the local static HTTP server, resolves and
// verifies either local or remote preview access (falling back cleanly to an
// ssh -L port-forward command if all remote transports fail), prints the
// verified result, and keeps serving until ctx is cancelled or the idle timeout
// elapses.
func Run(ctx context.Context, opts Options, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = defaultLookPath
	}
	hostnameFn := opts.Hostname
	if hostnameFn == nil {
		hostnameFn = os.Hostname
	}
	openBrowser := opts.OpenBrowser
	if openBrowser == nil {
		openBrowser = OpenBrowser
	}

	mode, err := ResolveMode(opts.ForceLocal, opts.ForceRemote, goos, lookup)
	if err != nil {
		return &UsageError{Err: err}
	}

	idleTimeout := opts.IdleTimeout
	if !opts.DisableIdleTimeout && idleTimeout == 0 {
		idleTimeout = DefaultIdleTimeout
	}
	if idleTimeout < 0 {
		return &UsageError{Err: errors.New("--timeout must be non-negative")}
	}

	verifyTimeout := opts.VerifyTimeout
	if verifyTimeout == 0 {
		verifyTimeout = DefaultVerifyTimeout
	}
	if verifyTimeout < 0 {
		return &UsageError{Err: errors.New("--verify-timeout must be positive")}
	}

	urlCmd := strings.TrimSpace(opts.URLCmd)
	if urlCmd == "" {
		if envCmd, ok := lookup("SPINDLE_PREVIEW_URL_CMD"); ok {
			urlCmd = strings.TrimSpace(envCmd)
		}
	}

	info, err := ValidateDir(opts.Dir)
	if err != nil {
		return err
	}

	srv, err := StartServer(info.CanonicalDir)
	if err != nil {
		return err
	}
	var activeTunnel Tunnel
	defer func() {
		if activeTunnel != nil {
			_ = activeTunnel.Close()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Close(shutdownCtx)
	}()

	// Always verify the local 127.0.0.1 server first.
	localBase := srv.BaseURL()
	localVerifyOpts := VerifyOptions{
		RequireHTTPS:   false,
		Timeout:        verifyTimeout,
		InitialBackoff: opts.VerifyBackoff,
		Client:         opts.VerifyClient,
	}
	if err := VerifyURL(ctx, joinURLPath(localBase, info.Target), info.Marker, localVerifyOpts); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("local preview verification failed: %w", err)
	}

	var result Result
	switch mode {
	case ModeLocal:
		result = Result{
			Mode:      ModeLocal,
			BaseURL:   localBase,
			Files:     info.Files,
			URLs:      buildURLs(localBase, info.Files),
			Transport: "local",
		}
		if opts.Open {
			if err := openBrowser(goos, joinURLPath(localBase, info.Target)); err != nil {
				fmt.Fprintf(stderr, "warning: could not open browser: %v\n", err)
			}
		}

	case ModeRemote:
		transports := opts.Transports
		if transports == nil {
			transports = DefaultTransports(urlCmd, lookPath)
		}

		var failures []string
		for _, tr := range transports {
			if ctx.Err() != nil {
				return nil
			}
			tun, startErr := tr.Start(ctx, srv.Port(), info.CanonicalDir)
			if startErr != nil {
				if ctx.Err() != nil {
					return nil
				}
				failures = append(failures, fmt.Sprintf("%s: %v", tr.Name(), startErr))
				continue
			}
			if ctx.Err() != nil {
				_ = tun.Close()
				return nil
			}
			base := strings.TrimRight(strings.TrimSpace(tun.BaseURL()), "/")
			verifyErr := VerifyURL(ctx, joinURLPath(base, info.Target), info.Marker, VerifyOptions{
				RequireHTTPS:   true,
				Timeout:        verifyTimeout,
				InitialBackoff: opts.VerifyBackoff,
				Client:         opts.VerifyClient,
			})
			if verifyErr != nil {
				_ = tun.Close()
				if ctx.Err() != nil {
					return nil
				}
				failures = append(failures, fmt.Sprintf("%s: verification failed: %v", tr.Name(), verifyErr))
				continue
			}
			activeTunnel = tun
			result = Result{
				Mode:      ModeRemote,
				BaseURL:   base,
				Files:     info.Files,
				URLs:      buildURLs(base, info.Files),
				Transport: tr.Name(),
			}
			break
		}

		if ctx.Err() != nil {
			return nil
		}
		if activeTunnel == nil {
			if len(transports) == 0 {
				fmt.Fprintln(stderr, "note: no remote tunnel binaries found (cloudflared, tailscale, ngrok); falling back to ssh port-forwarding")
			} else {
				fmt.Fprintf(stderr, "note: all remote transports failed (%s); falling back to ssh port-forwarding\n", strings.Join(failures, "; "))
			}
			host, _ := hostnameFn()
			result = Result{
				Mode:       ModeSSHForward,
				BaseURL:    localBase,
				Files:      info.Files,
				URLs:       buildURLs(localBase, info.Files),
				Transport:  "ssh-forward",
				SSHCommand: SSHForwardCommand(srv.Port(), host),
			}
		}

	case ModeSSHForward:
		host, _ := hostnameFn()
		result = Result{
			Mode:       ModeSSHForward,
			BaseURL:    localBase,
			Files:      info.Files,
			URLs:       buildURLs(localBase, info.Files),
			Transport:  "ssh-forward",
			SSHCommand: SSHForwardCommand(srv.Port(), host),
		}
	}

	if err := writeResult(stdout, result, opts.JSON, idleTimeout, opts.DisableIdleTimeout); err != nil {
		return err
	}
	if opts.OnReady != nil {
		opts.OnReady(result)
	}

	return waitForShutdown(ctx, srv, idleTimeout, opts.DisableIdleTimeout, stderr)
}

func joinURLPath(baseURL, relSlashPath string) string {
	base := strings.TrimRight(baseURL, "/")
	parts := strings.Split(relSlashPath, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return base + "/" + strings.Join(parts, "/")
}

func buildURLs(baseURL string, files []string) []string {
	urls := make([]string, len(files))
	for i, f := range files {
		urls[i] = joinURLPath(baseURL, f)
	}
	return urls
}

func writeResult(w io.Writer, res Result, asJSON bool, idleTimeout time.Duration, disableIdle bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		return enc.Encode(res)
	}

	switch res.Mode {
	case ModeLocal:
		fmt.Fprintln(w, "Preview ready (local):")
		for _, u := range res.URLs {
			fmt.Fprintf(w, "  %s\n", u)
		}
	case ModeRemote:
		fmt.Fprintf(w, "Preview ready (remote via %s):\n", res.Transport)
		for _, u := range res.URLs {
			fmt.Fprintf(w, "  %s\n", u)
		}
	case ModeSSHForward:
		fmt.Fprintf(w, "Remote tunnels unavailable; local preview server is running at %s.\n", res.BaseURL)
		fmt.Fprintln(w, "Forward the port from your machine:")
		fmt.Fprintf(w, "  %s\n", res.SSHCommand)
		fmt.Fprintln(w, "Then open:")
		for _, u := range res.URLs {
			fmt.Fprintf(w, "  %s\n", u)
		}
	}
	if disableIdle || idleTimeout == 0 {
		fmt.Fprintln(w, "Press Ctrl-C to stop (idle timeout disabled).")
	} else {
		fmt.Fprintf(w, "Press Ctrl-C to stop (idle timeout: %s).\n", idleTimeout)
	}
	return nil
}

func waitForShutdown(ctx context.Context, srv *Server, idleTimeout time.Duration, disableIdle bool, stderr io.Writer) error {
	if disableIdle || idleTimeout <= 0 {
		select {
		case <-ctx.Done():
			return nil
		case err := <-srv.Err():
			return err
		}
	}

	pollInterval := idleTimeout / 4
	if pollInterval < 10*time.Millisecond {
		pollInterval = 10 * time.Millisecond
	}
	if pollInterval > 5*time.Second {
		pollInterval = 5 * time.Second
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-srv.Err():
			return err
		case <-ticker.C:
			if time.Since(srv.LastActivity()) >= idleTimeout {
				fmt.Fprintf(stderr, "preview idle for %s; shutting down\n", idleTimeout)
				return nil
			}
		}
	}
}
