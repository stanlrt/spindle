package preview

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultVerifyTimeout is the default per-transport end-to-end verification
	// timeout.
	DefaultVerifyTimeout = 15 * time.Second

	defaultInitialBackoff = 500 * time.Millisecond
	defaultMaxBackoff     = 1 * time.Second
	maxVerifyBodyBytes    = 4 << 20 // 4 MiB
	maxVerifyRedirects    = 5
)

// VerifyOptions controls end-to-end verification of a preview URL.
type VerifyOptions struct {
	// RequireHTTPS rejects non-https URLs and HTTPS->HTTP redirects.
	RequireHTTPS bool
	// Timeout is the overall deadline across retries (defaults to DefaultVerifyTimeout).
	Timeout time.Duration
	// InitialBackoff is the initial delay before retrying (defaults to 500ms).
	InitialBackoff time.Duration
	// MaxBackoff caps retry backoff (defaults to 1s).
	MaxBackoff time.Duration
	// Client overrides the HTTP client used for verification (nil builds a strict
	// TLS 1.2+ client with certificate verification enabled).
	Client *http.Client
}

// VerifyURL performs an end-to-end HTTP(S) check against targetURL, retrying
// transient failures with backoff up to opts.Timeout. It succeeds only when:
//  1. Scheme rules hold (https:// required when RequireHTTPS is true, no downgrade)
//  2. TLS certificate validation passes (TLS 1.2+, strict CA validation)
//  3. Response status is 200 OK
//  4. Content-Type starts with text/html
//  5. Response body contains expectedMarker
func VerifyURL(ctx context.Context, targetURL, expectedMarker string, opts VerifyOptions) error {
	if strings.TrimSpace(expectedMarker) == "" {
		return errors.New("expected verification marker is empty")
	}
	u, err := url.Parse(targetURL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid preview URL %q", targetURL)
	}
	if opts.RequireHTTPS {
		if u.Scheme != "https" {
			return fmt.Errorf("remote preview URL %q must use https scheme", targetURL)
		}
	} else if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported preview URL scheme %q", u.Scheme)
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultVerifyTimeout
	}
	backoff := opts.InitialBackoff
	if backoff <= 0 {
		backoff = defaultInitialBackoff
	}
	maxBackoff := opts.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultMaxBackoff
	}
	if maxBackoff < backoff {
		maxBackoff = backoff
	}

	verifyCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	client, cleanup := buildVerifyClient(opts.Client, opts.RequireHTTPS)
	if cleanup != nil {
		defer cleanup()
	}

	var lastErr error
	for {
		err := verifyOnce(verifyCtx, client, targetURL, expectedMarker)
		if err == nil {
			return nil
		}
		if isPermanentVerifyError(err) {
			return err
		}
		// Preserve an earlier diagnostic error rather than overwriting it when a
		// final retry is cut short by verifyCtx expiring.
		if lastErr == nil || !errors.Is(err, context.DeadlineExceeded) {
			lastErr = err
		}

		// Wait for backoff or context expiration before retrying.
		timer := time.NewTimer(backoff)
		select {
		case <-verifyCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("verification timed out after %s: %w", timeout, lastErr)
		case <-timer.C:
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func buildVerifyClient(base *http.Client, requireHTTPS bool) (*http.Client, func()) {
	var c http.Client
	var cleanup func()
	if base != nil {
		c = *base
	} else {
		tr := &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 15 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout: 5 * time.Second,
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
		}
		c = http.Client{Transport: tr}
		cleanup = tr.CloseIdleConnections
	}

	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxVerifyRedirects {
			return permanentError{err: fmt.Errorf("stopped after %d redirects", maxVerifyRedirects)}
		}
		if requireHTTPS && req.URL.Scheme != "https" {
			return permanentError{err: fmt.Errorf("refused redirect downgrade to %q", req.URL.Scheme)}
		}
		if !requireHTTPS {
			host := req.URL.Hostname()
			if host != "127.0.0.1" && host != "localhost" && host != "::1" {
				return permanentError{err: fmt.Errorf("refused local redirect to non-loopback host %q", host)}
			}
		}
		return nil
	}
	return &c, cleanup
}

type permanentError struct {
	err error
}

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

func isPermanentVerifyError(err error) bool {
	var perm permanentError
	if errors.As(err, &perm) {
		return true
	}
	var unknownAuth x509.UnknownAuthorityError
	var certInvalid x509.CertificateInvalidError
	var hostErr x509.HostnameError
	return errors.As(err, &unknownAuth) || errors.As(err, &certInvalid) || errors.As(err, &hostErr)
}

func verifyOnce(ctx context.Context, client *http.Client, targetURL, expectedMarker string) error {
	attemptTimeout := 5 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < attemptTimeout {
			attemptTimeout = rem
		}
	}
	attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return permanentError{err: fmt.Errorf("build request: %w", err)}
	}
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxVerifyBodyBytes))
	if readErr != nil {
		return fmt.Errorf("read response body: %w", readErr)
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}

	rawCT := resp.Header.Get("Content-Type")
	mediaType, _, ctErr := mime.ParseMediaType(rawCT)
	if ctErr != nil || mediaType != "text/html" {
		return fmt.Errorf("unexpected Content-Type %q (want text/html)", rawCT)
	}

	if !bytes.Contains(body, []byte(expectedMarker)) {
		return errors.New("response body missing expected HTML marker (possible tunnel warning or interstitial page)")
	}
	return nil
}
