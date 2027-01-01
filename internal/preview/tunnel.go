package preview

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultTunnelStartTimeout = 20 * time.Second

// Tunnel represents an active remote tunnel publishing the local preview server.
type Tunnel interface {
	BaseURL() string
	Close() error
}

// Transport launches a remote tunnel for a local loopback preview server.
type Transport interface {
	Name() string
	Start(ctx context.Context, localPort int, dir string) (Tunnel, error)
}

var (
	reCloudflaredURL  = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)
	reTailscaleURL    = regexp.MustCompile(`https://[a-zA-Z0-9.-]+\.ts\.net(?::\d+)?`)
	reNgrokStartedURL = regexp.MustCompile(`url="?(https://[^\s"]+)"?`)
	reNgrokURL        = regexp.MustCompile(`https://[a-zA-Z0-9.-]+\.ngrok(?:-free)?\.(?:app|io|dev)`)
	reAnyHTTPSURL     = regexp.MustCompile(`https://[^\s"'<>]+`)
)

// DefaultTransports builds the ordered remote transport ladder:
//  1. Custom SPINDLE_PREVIEW_URL_CMD (when configured)
//  2. cloudflared (native, or via bunx / npx)
//  3. tailscale funnel (public HTTPS funnel only)
//  4. ngrok
func DefaultTransports(urlCmd string, lookPath func(string) (string, bool)) []Transport {
	if lookPath == nil {
		lookPath = defaultLookPath
	}
	var ladder []Transport

	if strings.TrimSpace(urlCmd) != "" {
		ladder = append(ladder, NewURLCmdTransport(urlCmd))
	}

	if bin, ok := lookPath("cloudflared"); ok {
		ladder = append(ladder, NewCloudflaredTransport(bin, nil))
	} else if bin, ok := lookPath("bunx"); ok {
		ladder = append(ladder, NewCloudflaredTransport(bin, []string{"cloudflared"}))
	} else if bin, ok := lookPath("npx"); ok {
		ladder = append(ladder, NewCloudflaredTransport(bin, []string{"-y", "cloudflared"}))
	}

	if bin, ok := lookPath("tailscale"); ok {
		ladder = append(ladder, NewTailscaleTransport(bin))
	}

	if bin, ok := lookPath("ngrok"); ok {
		ladder = append(ladder, NewNgrokTransport(bin))
	}

	return ladder
}

func defaultLookPath(name string) (string, bool) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", false
	}
	return p, true
}

// NewURLCmdTransport creates a transport backed by a user- or repo-configured
// shell command. The command receives SPINDLE_PREVIEW_PORT and
// SPINDLE_PREVIEW_DIR in its environment and prints the public HTTPS base URL
// on stdout.
func NewURLCmdTransport(command string) Transport {
	return &urlCmdTransport{command: command}
}

type urlCmdTransport struct {
	command string
}

func (t *urlCmdTransport) Name() string { return "url-cmd" }

func (t *urlCmdTransport) Start(ctx context.Context, localPort int, dir string) (Tunnel, error) {
	cmd := shellCommand(t.command)
	cmd.Env = append(os.Environ(),
		"SPINDLE_PREVIEW_PORT="+strconv.Itoa(localPort),
		"SPINDLE_PREVIEW_DIR="+dir,
	)
	return startProcessTunnel(ctx, cmd, true, extractURLCmdLine, defaultTunnelStartTimeout)
}

func extractURLCmdLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ""
	}
	if m := reAnyHTTPSURL.FindString(trimmed); m != "" {
		return strings.TrimRight(m, "/.,;)")
	}
	// Also accept a plain URL line so VerifyURL reports a clear scheme error
	// if a custom command emits http://.
	if u, err := url.Parse(trimmed); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return strings.TrimRight(trimmed, "/")
	}
	return ""
}

// NewCloudflaredTransport creates a cloudflared quick-tunnel transport.
func NewCloudflaredTransport(bin string, prefixArgs []string) Transport {
	return &cloudflaredTransport{bin: bin, prefixArgs: prefixArgs}
}

type cloudflaredTransport struct {
	bin        string
	prefixArgs []string
}

func (t *cloudflaredTransport) Name() string { return "cloudflared" }

func (t *cloudflaredTransport) Start(ctx context.Context, localPort int, _ string) (Tunnel, error) {
	args := make([]string, 0, len(t.prefixArgs)+3)
	args = append(args, t.prefixArgs...)
	args = append(args, "tunnel", "--url", fmt.Sprintf("http://127.0.0.1:%d", localPort))
	cmd := exec.Command(t.bin, args...)
	return startProcessTunnel(ctx, cmd, false, extractCloudflaredURL, defaultTunnelStartTimeout)
}

func extractCloudflaredURL(line string) string {
	return reCloudflaredURL.FindString(line)
}

// NewTailscaleTransport creates a public tailscale funnel transport.
func NewTailscaleTransport(bin string) Transport {
	return &tailscaleTransport{bin: bin}
}

type tailscaleTransport struct {
	bin string
}

func (t *tailscaleTransport) Name() string { return "tailscale" }

func (t *tailscaleTransport) Start(ctx context.Context, localPort int, _ string) (Tunnel, error) {
	cmd := exec.Command(t.bin, "funnel", fmt.Sprintf("http://127.0.0.1:%d", localPort))
	return startProcessTunnel(ctx, cmd, false, extractTailscaleURL, defaultTunnelStartTimeout)
}

func extractTailscaleURL(line string) string {
	return reTailscaleURL.FindString(line)
}

// NewNgrokTransport creates an ngrok HTTP tunnel transport.
func NewNgrokTransport(bin string) Transport {
	return &ngrokTransport{bin: bin}
}

type ngrokTransport struct {
	bin string
}

func (t *ngrokTransport) Name() string { return "ngrok" }

func (t *ngrokTransport) Start(ctx context.Context, localPort int, _ string) (Tunnel, error) {
	cmd := exec.Command(t.bin, "http", fmt.Sprintf("127.0.0.1:%d", localPort), "--log=stdout", "--log-format=logfmt")
	return startProcessTunnel(ctx, cmd, false, extractNgrokURL, defaultTunnelStartTimeout)
}

func extractNgrokURL(line string) string {
	if strings.Contains(line, `msg="started tunnel"`) {
		if m := reNgrokStartedURL.FindStringSubmatch(line); len(m) == 2 {
			return strings.TrimRight(m[1], "/")
		}
	}
	return reNgrokURL.FindString(line)
}

type processTunnel struct {
	baseURL   string
	cmd       *exec.Cmd
	waitDone  chan struct{}
	closeOnce sync.Once
}

func (p *processTunnel) BaseURL() string {
	return p.baseURL
}

func (p *processTunnel) Close() error {
	p.closeOnce.Do(func() {
		select {
		case <-p.waitDone:
			return
		default:
		}
		killProcessGroup(p.cmd, p.waitDone)
	})
	return nil
}

// startProcessTunnel starts cmd in its own process group, scans stdout (or
// combined stdout+stderr when stdoutOnly is false) until matchLine extracts a
// non-empty base URL, and keeps draining output in the background so the child
// process never blocks on a full pipe.
func startProcessTunnel(
	ctx context.Context,
	cmd *exec.Cmd,
	stdoutOnly bool,
	matchLine func(string) string,
	startTimeout time.Duration,
) (*processTunnel, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	configureProcessGroup(cmd)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdoutPipe.Close()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	waitDone := make(chan struct{})
	var waitErr error
	var waitMu sync.Mutex

	lines := make(chan string, 64)
	stopEmit := make(chan struct{})
	var stopEmitOnce sync.Once
	endEmit := func() { stopEmitOnce.Do(func() { close(stopEmit) }) }

	var errSnippetMu sync.Mutex
	var errSnippet []string
	recordSnippet := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		errSnippetMu.Lock()
		if len(errSnippet) < 6 {
			errSnippet = append(errSnippet, s)
		}
		errSnippetMu.Unlock()
	}

	var scanWG sync.WaitGroup
	scanPipe := func(r io.Reader, emit bool, captureErr bool) {
		defer scanWG.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			line := sc.Text()
			if captureErr {
				recordSnippet(line)
			}
			if emit {
				select {
				case lines <- line:
				case <-stopEmit:
					emit = false
				}
			}
		}
		// Keep draining even if Scanner stopped early on an oversized line so the
		// child process never blocks writing to a full pipe buffer.
		_, _ = io.Copy(io.Discard, r)
	}

	scanWG.Add(2)
	go scanPipe(stdoutPipe, true, !stdoutOnly)
	go scanPipe(stderrPipe, !stdoutOnly, true)

	go func() {
		scanWG.Wait()
		err := cmd.Wait()
		waitMu.Lock()
		waitErr = err
		waitMu.Unlock()
		close(waitDone)
		close(lines)
	}()

	pt := &processTunnel{
		cmd:      cmd,
		waitDone: waitDone,
	}

	timer := time.NewTimer(startTimeout)
	defer timer.Stop()

	for {
		select {
		case line, ok := <-lines:
			if !ok {
				endEmit()
				waitMu.Lock()
				werr := waitErr
				waitMu.Unlock()
				errSnippetMu.Lock()
				detail := strings.Join(errSnippet, "; ")
				errSnippetMu.Unlock()
				if detail != "" {
					return nil, fmt.Errorf("tunnel exited before publishing a URL (%v): %s", werr, detail)
				}
				if werr != nil {
					return nil, fmt.Errorf("tunnel exited before publishing a URL: %w", werr)
				}
				return nil, errors.New("tunnel exited without publishing a URL")
			}
			if u := matchLine(line); u != "" {
				pt.baseURL = strings.TrimRight(u, "/")
				endEmit()
				return pt, nil
			}
		case <-timer.C:
			endEmit()
			_ = pt.Close()
			return nil, fmt.Errorf("timed out after %s waiting for tunnel URL", startTimeout)
		case <-ctx.Done():
			endEmit()
			_ = pt.Close()
			return nil, ctx.Err()
		}
	}
}
