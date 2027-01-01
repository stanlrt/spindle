package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeMockDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestValidateDir(t *testing.T) {
	t.Run("picks index.html when present", func(t *testing.T) {
		dir := writeMockDir(t, map[string]string{
			"alpha.html": "<html><title>Alpha</title></html>",
			"index.html": "<html><title>Home Mock</title></html>",
			"zebra.html": "<html><title>Zebra</title></html>",
			"style.css":  "body { color: red; }",
		})
		info, err := ValidateDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Target != "index.html" {
			t.Fatalf("Target = %q, want index.html", info.Target)
		}
		wantFiles := []string{"alpha.html", "index.html", "zebra.html"}
		if !reflect.DeepEqual(info.Files, wantFiles) {
			t.Fatalf("Files = %v, want %v", info.Files, wantFiles)
		}
		if info.Marker != "<title>Home Mock</title>" {
			t.Fatalf("Marker = %q", info.Marker)
		}
	})

	t.Run("picks first sorted html when index.html absent", func(t *testing.T) {
		dir := writeMockDir(t, map[string]string{
			"b.html": "<html><body><h1>B View</h1></body></html>",
			"a.html": "<html><body><h1>A View</h1></body></html>",
		})
		info, err := ValidateDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Target != "a.html" {
			t.Fatalf("Target = %q, want a.html", info.Target)
		}
		if !strings.Contains(info.Marker, "A View") {
			t.Fatalf("Marker = %q", info.Marker)
		}
	})

	t.Run("rejects empty directory without html", func(t *testing.T) {
		dir := writeMockDir(t, map[string]string{"notes.txt": "hello"})
		if _, err := ValidateDir(dir); err == nil {
			t.Fatal("expected error for directory with no .html files")
		}
	})

	t.Run("rejects symlink directory", func(t *testing.T) {
		realDir := writeMockDir(t, map[string]string{"index.html": "<p>hi</p>"})
		link := filepath.Join(t.TempDir(), "link-mocks")
		if err := os.Symlink(realDir, link); err != nil {
			t.Skip("symlinks unsupported:", err)
		}
		if _, err := ValidateDir(link); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink rejection, got: %v", err)
		}
	})
}

func TestRun_LocalModeServesPreventsTraversalAndCleansUp(t *testing.T) {
	parent := t.TempDir()
	secretPath := filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("TOP-SECRET-DATA"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "mocks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const mockHTML = "<!doctype html><html><head><title>Settings Panel Mock</title></head><body><h1>Settings</h1></body></html>"
	if err := os.WriteFile(filepath.Join(dir, "settings.html"), []byte(mockHTML), 0o644); err != nil {
		t.Fatal(err)
	}
	// Plant an escaping symlink inside dir to verify os.Root containment.
	_ = os.Symlink(secretPath, filepath.Join(dir, "escape.txt"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan Result, 1)
	var openedURL string
	var stdout, stderr bytes.Buffer

	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(ctx, Options{
			Dir:                dir,
			ForceLocal:         true,
			Open:               true,
			DisableIdleTimeout: true,
			VerifyTimeout:      2 * time.Second,
			VerifyBackoff:      10 * time.Millisecond,
			JSON:               true,
			GOOS:               "darwin",
			OpenBrowser: func(goos, u string) error {
				openedURL = u
				return nil
			},
			OnReady: func(r Result) { readyCh <- r },
		}, &stdout, &stderr)
	}()

	var res Result
	select {
	case res = <-readyCh:
	case err := <-errCh:
		t.Fatalf("Run exited early: %v (stderr=%s)", err, stderr.String())
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for local preview")
	}

	if res.Mode != ModeLocal || res.Transport != "local" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.HasPrefix(res.BaseURL, "http://127.0.0.1:") {
		t.Fatalf("BaseURL = %q, want 127.0.0.1 loopback", res.BaseURL)
	}
	if openedURL != res.BaseURL+"/settings.html" {
		t.Fatalf("openedURL = %q, want %q", openedURL, res.BaseURL+"/settings.html")
	}

	// Verify JSON printed on stdout.
	var decoded Result
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON stdout %q: %v", stdout.String(), err)
	}
	if decoded.BaseURL != res.BaseURL || !reflect.DeepEqual(decoded.Files, []string{"settings.html"}) {
		t.Fatalf("decoded JSON = %+v", decoded)
	}

	// Verify headers and content on valid file.
	resp, err := http.Get(res.BaseURL + "/settings.html")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /settings.html status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if !strings.Contains(string(body), "Settings Panel Mock") {
		t.Errorf("unexpected body: %q", string(body))
	}

	// Verify directory traversal and symlink escape are blocked.
	for _, attack := range []string{"/../secret.txt", "/%2e%2e/secret.txt", "/escape.txt"} {
		r, err := http.Get(res.BaseURL + attack)
		if err != nil {
			t.Fatalf("GET %s error: %v", attack, err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode == http.StatusOK || strings.Contains(string(b), "TOP-SECRET-DATA") {
			t.Fatalf("traversal/escape succeeded for %s: status=%d body=%q", attack, r.StatusCode, string(b))
		}
	}

	// Cancel context (simulates SIGINT/SIGTERM) and confirm clean teardown.
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run returned error on cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit promptly on cancel")
	}

	// Server must no longer accept connections after shutdown.
	if resp, err := http.Get(res.BaseURL + "/settings.html"); err == nil {
		resp.Body.Close()
		t.Fatal("expected HTTP server to be closed after teardown")
	}
}

func TestRun_IdleTimeoutResetsOnRequestAndShutsDown(t *testing.T) {
	dir := writeMockDir(t, map[string]string{
		"index.html": "<!doctype html><html><head><title>Idle Test</title></head><body>ok</body></html>",
	})

	readyCh := make(chan Result, 1)
	errCh := make(chan error, 1)
	var stdout, stderr bytes.Buffer

	start := time.Now()
	go func() {
		errCh <- Run(context.Background(), Options{
			Dir:           dir,
			ForceLocal:    true,
			IdleTimeout:   180 * time.Millisecond,
			VerifyTimeout: 2 * time.Second,
			VerifyBackoff: 10 * time.Millisecond,
			OnReady:       func(r Result) { readyCh <- r },
		}, &stdout, &stderr)
	}()

	res := <-readyCh

	// Hit server after 100ms to reset the 180ms idle timer.
	time.Sleep(100 * time.Millisecond)
	resp, err := http.Get(res.BaseURL + "/")
	if err != nil {
		t.Fatalf("keepalive request failed: %v", err)
	}
	resp.Body.Close()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run returned error on idle shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not shut down after idle timeout")
	}

	elapsed := time.Since(start)
	if elapsed < 250*time.Millisecond {
		t.Errorf("idle timeout did not appear to reset on request: elapsed=%s", elapsed)
	}
}

type fakeTunnel struct {
	baseURL string
	closed  atomic.Int32
}

func (f *fakeTunnel) BaseURL() string { return f.baseURL }
func (f *fakeTunnel) Close() error {
	f.closed.Add(1)
	return nil
}

type fakeTransport struct {
	name    string
	startFn func(ctx context.Context, localPort int, dir string) (Tunnel, error)
}

func (f *fakeTransport) Name() string { return f.name }
func (f *fakeTransport) Start(ctx context.Context, localPort int, dir string) (Tunnel, error) {
	return f.startFn(ctx, localPort, dir)
}

func TestRun_RemoteTransportLadderRetriesAndCleansUpBrokenTunnel(t *testing.T) {
	dir := writeMockDir(t, map[string]string{
		"index.html": "<!doctype html><html><head><title>Billing Drawer Mock</title></head><body>drawer</body></html>",
	})

	// Transport 1 returns an HTTPS server serving a tunnel interstitial (200 OK without marker).
	badTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><title>Tunnel Interstitial</title><body>Click to continue</body></html>"))
	}))
	defer badTLS.Close()
	badTunnel := &fakeTunnel{baseURL: badTLS.URL}

	// Transport 2 starts an HTTPS reverse proxy to the real local loopback preview server.
	var goodTLS *httptest.Server
	var goodTunnel *fakeTunnel

	var combinedClient *http.Client
	tr1 := &fakeTransport{
		name: "broken-first",
		startFn: func(_ context.Context, _ int, _ string) (Tunnel, error) {
			return badTunnel, nil
		},
	}
	tr2 := &fakeTransport{
		name: "good-second",
		startFn: func(_ context.Context, localPort int, _ string) (Tunnel, error) {
			target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", localPort))
			goodTLS.Config.Handler = httputil.NewSingleHostReverseProxy(target)
			goodTunnel = &fakeTunnel{baseURL: goodTLS.URL}
			return goodTunnel, nil
		},
	}
	// Pre-create goodTLS so we can trust its test CA in combinedClient.
	goodTLS = httptest.NewTLSServer(http.NotFoundHandler())
	defer goodTLS.Close()

	// Build a client that trusts BOTH badTLS and goodTLS test certs (strict TLS, no InsecureSkipVerify!).
	pool := badTLS.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs.Clone()
	pool.AddCert(goodTLS.Certificate())
	trClone := badTLS.Client().Transport.(*http.Transport).Clone()
	trClone.TLSClientConfig.RootCAs = pool
	combinedClient = &http.Client{Transport: trClone}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan Result, 1)
	errCh := make(chan error, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		errCh <- Run(ctx, Options{
			Dir:                dir,
			ForceRemote:        true,
			JSON:               true,
			DisableIdleTimeout: true,
			VerifyTimeout:      150 * time.Millisecond,
			VerifyBackoff:      20 * time.Millisecond,
			Transports:         []Transport{tr1, tr2},
			VerifyClient:       combinedClient,
			OnReady:            func(r Result) { readyCh <- r },
		}, &stdout, &stderr)
	}()

	var res Result
	select {
	case res = <-readyCh:
	case err := <-errCh:
		t.Fatalf("Run exited early: %v (stderr=%s)", err, stderr.String())
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for remote preview")
	}

	if badTunnel.closed.Load() != 1 {
		t.Fatalf("broken first tunnel Close() count = %d, want 1", badTunnel.closed.Load())
	}
	if res.Mode != ModeRemote || res.Transport != "good-second" || res.BaseURL != goodTLS.URL {
		t.Fatalf("unexpected remote result: %+v", res)
	}
	if len(res.URLs) != 1 || res.URLs[0] != goodTLS.URL+"/index.html" {
		t.Fatalf("unexpected remote URLs: %+v", res.URLs)
	}

	// Cancel and verify active tunnel is closed cleanly.
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if goodTunnel.closed.Load() != 1 {
		t.Fatalf("active second tunnel Close() count = %d, want 1", goodTunnel.closed.Load())
	}
}

func TestRun_AllRemoteTransportsFailFallsBackToSSHForward(t *testing.T) {
	dir := writeMockDir(t, map[string]string{
		"dashboard.html": "<!doctype html><html><head><title>Dashboard Mock</title></head><body>ok</body></html>",
	})

	failing := &fakeTransport{
		name: "offline-tunnel",
		startFn: func(_ context.Context, _ int, _ string) (Tunnel, error) {
			return nil, errors.New("outbound blocked")
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan Result, 1)
	errCh := make(chan error, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		errCh <- Run(ctx, Options{
			Dir:                dir,
			ForceRemote:        true,
			JSON:               true,
			DisableIdleTimeout: true,
			VerifyTimeout:      2 * time.Second,
			VerifyBackoff:      10 * time.Millisecond,
			Transports:         []Transport{failing},
			Hostname:           func() (string, error) { return "build-box", nil },
			OnReady:            func(r Result) { readyCh <- r },
		}, &stdout, &stderr)
	}()

	res := <-readyCh
	if res.Mode != ModeSSHForward || res.Transport != "ssh-forward" {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
	if !strings.HasPrefix(res.SSHCommand, "ssh -L ") || !strings.HasSuffix(res.SSHCommand, " build-box") {
		t.Fatalf("unexpected SSHCommand: %q", res.SSHCommand)
	}
	if !strings.Contains(stderr.String(), "outbound blocked") {
		t.Errorf("expected stderr to explain tunnel failure, got: %q", stderr.String())
	}

	// Local server MUST still be healthy and serving while in ssh-forward fallback mode.
	resp, err := http.Get(res.BaseURL + "/dashboard.html")
	if err != nil {
		t.Fatalf("local fallback server unreachable: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Dashboard Mock") {
		t.Fatalf("unexpected fallback response: status=%d body=%q", resp.StatusCode, string(body))
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run returned error on fallback cancel: %v", err)
	}
}

func TestDefaultTransportsOrdering(t *testing.T) {
	allBins := func(name string) (string, bool) {
		switch name {
		case "cloudflared", "tailscale", "ngrok":
			return "/usr/bin/" + name, true
		default:
			return "", false
		}
	}
	got := DefaultTransports("echo https://custom.example.com", allBins)
	var names []string
	for _, tr := range got {
		names = append(names, tr.Name())
	}
	want := []string{"url-cmd", "cloudflared", "tailscale", "ngrok"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("DefaultTransports names = %v, want %v", names, want)
	}

	// Without native cloudflared, bunx is selected for cloudflared.
	bunxOnly := func(name string) (string, bool) {
		if name == "bunx" {
			return "/usr/bin/bunx", true
		}
		return "", false
	}
	got2 := DefaultTransports("", bunxOnly)
	if len(got2) != 1 || got2[0].Name() != "cloudflared" {
		t.Fatalf("bunx fallback = %+v", got2)
	}
}

func TestURLCmdTransportReceivesEnvAndCleansUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh script test is unix-only")
	}
	tr := NewURLCmdTransport(`printf 'https://preview-%s.example.test\n' "$SPINDLE_PREVIEW_PORT"; sleep 30`)
	tun, err := tr.Start(context.Background(), 45678, "/tmp/mocks")
	if err != nil {
		t.Fatalf("URLCmdTransport.Start failed: %v", err)
	}
	if tun.BaseURL() != "https://preview-45678.example.test" {
		_ = tun.Close()
		t.Fatalf("BaseURL = %q", tun.BaseURL())
	}
	// Close must terminate the sleeping subprocess promptly.
	done := make(chan struct{})
	go func() {
		_ = tun.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("URLCmdTransport Close() did not terminate child promptly")
	}
}

func TestExtractMarkerEdgeCases(t *testing.T) {
	t.Run("unicode İ and K before title preserve exact byte offsets", func(t *testing.T) {
		raw := []byte("<!doctype html><html><head><!-- İSTANBUL Kelvin --><TITLE>Unicode Safe Mock</TITLE></head><body>ok</body></html>")
		got := ExtractMarker(raw)
		if got != "<TITLE>Unicode Safe Mock</TITLE>" {
			t.Fatalf("ExtractMarker = %q, want %q", got, "<TITLE>Unicode Safe Mock</TITLE>")
		}
		if !bytes.Contains(raw, []byte(got)) {
			t.Fatalf("marker %q is not a verbatim substring of raw HTML", got)
		}
	})

	t.Run("titlebar element before real title is ignored", func(t *testing.T) {
		raw := []byte("<!doctype html><html><head><titlebar>Banner</titlebar><title lang=\"en\">Real Page Title</title></head></html>")
		got := ExtractMarker(raw)
		if got != `<title lang="en">Real Page Title</title>` {
			t.Fatalf("ExtractMarker = %q", got)
		}
	})

	t.Run("html larger than 4 MiB extracts marker within verified prefix", func(t *testing.T) {
		var buf bytes.Buffer
		buf.WriteString("<!doctype html>\n<html>\n<body>\n<h1>Early Header Marker</h1>\n")
		pad := strings.Repeat("a", 4096) + "\n"
		for buf.Len() <= maxVerifyBodyBytes+8192 {
			buf.WriteString(pad)
		}
		buf.WriteString("<title>Late Title Past 4MiB</title>\n</body></html>")
		raw := buf.Bytes()

		got := ExtractMarker(raw)
		if got == "" {
			t.Fatal("ExtractMarker returned empty string for >4 MiB HTML")
		}
		if strings.Contains(got, "Late Title Past 4MiB") {
			t.Fatalf("marker %q came from past maxVerifyBodyBytes", got)
		}
		if !bytes.Contains(raw[:maxVerifyBodyBytes], []byte(got)) {
			t.Fatalf("marker %q not found in first %d bytes", got, maxVerifyBodyBytes)
		}
	})

	t.Run("minimal boilerplate-only html falls back cleanly", func(t *testing.T) {
		raw := []byte("<!doctype html>\n<html>\n</html>\n")
		got := ExtractMarker(raw)
		if got != "<!doctype html>" || !bytes.Contains(raw, []byte(got)) {
			t.Fatalf("ExtractMarker = %q", got)
		}
	})
}

func TestRun_SpecialFilenameEncodingHiddenDotfilesAndOpenTarget(t *testing.T) {
	dir := writeMockDir(t, map[string]string{
		"a page #1?%.html": "<!doctype html><html><head><title>Special Chars Mock</title></head><body>special</body></html>",
		"index.html":       "<!doctype html><html><head><title>Index Target Mock</title></head><body>index</body></html>",
		".env":             "SECRET_TOKEN=should-never-serve",
		".git/config":      "[core]\n\trepositoryformatversion = 0\n",
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan Result, 1)
	errCh := make(chan error, 1)
	var openedURL string
	var stdout, stderr bytes.Buffer

	go func() {
		errCh <- Run(ctx, Options{
			Dir:                dir,
			ForceLocal:         true,
			Open:               true,
			DisableIdleTimeout: true,
			VerifyTimeout:      2 * time.Second,
			VerifyBackoff:      10 * time.Millisecond,
			JSON:               true,
			GOOS:               "darwin",
			OpenBrowser: func(_ string, u string) error {
				openedURL = u
				return nil
			},
			OnReady: func(r Result) { readyCh <- r },
		}, &stdout, &stderr)
	}()

	res := <-readyCh

	// --open must target index.html (info.Target), NOT result.URLs[0] ("a page #1?%.html").
	if openedURL != res.BaseURL+"/index.html" {
		t.Fatalf("openedURL = %q, want %q", openedURL, res.BaseURL+"/index.html")
	}

	// Verify URL encoding of spaces, #, ?, % in result.URLs and that fetching it works.
	wantEncoded := res.BaseURL + "/a%20page%20%231%3F%25.html"
	if len(res.URLs) != 2 || res.URLs[0] != wantEncoded {
		t.Fatalf("URLs = %v, want first=%q", res.URLs, wantEncoded)
	}
	resp, err := http.Get(wantEncoded)
	if err != nil {
		t.Fatalf("GET encoded URL failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Special Chars Mock") {
		t.Fatalf("GET %s: status=%d body=%q", wantEncoded, resp.StatusCode, string(body))
	}

	// Hidden dotfiles and dotdirs MUST return 404.
	for _, hidden := range []string{"/.env", "/.git/config", "/sub/..%2f.env"} {
		r, err := http.Get(res.BaseURL + hidden)
		if err != nil {
			t.Fatalf("GET %s error: %v", hidden, err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusNotFound || strings.Contains(string(b), "SECRET_TOKEN") {
			t.Fatalf("hidden path %s leaked: status=%d body=%q", hidden, r.StatusCode, string(b))
		}
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run error on cancel: %v", err)
	}
}

func TestRun_SpecialCharTargetFileVerifiesEndToEnd(t *testing.T) {
	dir := writeMockDir(t, map[string]string{
		"flow #2? 100%.html": "<!doctype html><html><head><title>Encoded Target</title></head><body>ok</body></html>",
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan Result, 1)
	errCh := make(chan error, 1)
	var stdout, stderr bytes.Buffer

	go func() {
		errCh <- Run(ctx, Options{
			Dir:                dir,
			ForceLocal:         true,
			DisableIdleTimeout: true,
			VerifyTimeout:      2 * time.Second,
			VerifyBackoff:      10 * time.Millisecond,
			OnReady:            func(r Result) { readyCh <- r },
		}, &stdout, &stderr)
	}()

	res := <-readyCh
	want := res.BaseURL + "/flow%20%232%3F%20100%25.html"
	if len(res.URLs) != 1 || res.URLs[0] != want {
		t.Fatalf("URLs = %v, want [%q]", res.URLs, want)
	}
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
}

func TestRun_ContextCancelDuringRemoteStartDoesNotFallbackToSSHForward(t *testing.T) {
	dir := writeMockDir(t, map[string]string{
		"index.html": "<!doctype html><html><head><title>Cancel Remote</title></head><body>ok</body></html>",
	})

	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	blockingTr := &fakeTransport{
		name: "slow-tunnel",
		startFn: func(tctx context.Context, _ int, _ string) (Tunnel, error) {
			close(started)
			<-tctx.Done()
			return nil, tctx.Err()
		},
	}

	var stdout, stderr bytes.Buffer
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(ctx, Options{
			Dir:                dir,
			ForceRemote:        true,
			JSON:               true,
			DisableIdleTimeout: true,
			VerifyTimeout:      2 * time.Second,
			VerifyBackoff:      10 * time.Millisecond,
			Transports:         []Transport{blockingTr},
		}, &stdout, &stderr)
	}()

	<-started
	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run returned error on cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit promptly after context cancel")
	}

	if stdout.Len() != 0 {
		t.Errorf("expected no ssh-forward stdout on cancel, got: %q", stdout.String())
	}
	if strings.Contains(stderr.String(), "ssh port-forwarding") {
		t.Errorf("expected no ssh-forward fallback note on cancel, got stderr: %q", stderr.String())
	}
}

func TestTunnelURLExtractors(t *testing.T) {
	if got := extractCloudflaredURL("INF |  https://gentle-river-42.trycloudflare.com  |"); got != "https://gentle-river-42.trycloudflare.com" {
		t.Errorf("extractCloudflaredURL = %q", got)
	}
	if got := extractCloudflaredURL("INF unrelated https://example.com"); got != "" {
		t.Errorf("extractCloudflaredURL non-match = %q", got)
	}

	if got := extractTailscaleURL("Available on the internet:\nhttps://node.tail1234.ts.net/"); got != "https://node.tail1234.ts.net" {
		t.Errorf("extractTailscaleURL = %q", got)
	}
	if got := extractTailscaleURL("https://node.tail1234.ts.net:8443"); got != "https://node.tail1234.ts.net:8443" {
		t.Errorf("extractTailscaleURL with port = %q", got)
	}

	// Custom ngrok domain on msg="started tunnel" line.
	if got := extractNgrokURL(`t=2027-01-01 lvl=info msg="started tunnel" obj=tunnels name=command_line addr=http://127.0.0.1:43210 url=https://preview.custom-domain.dev/`); got != "https://preview.custom-domain.dev" {
		t.Errorf("extractNgrokURL custom domain = %q", got)
	}
	// Unrelated ngrok log line with url= must NOT match.
	if got := extractNgrokURL(`t=2027-01-01 lvl=info msg="connecting" url=https://connect.ngrok-agent.com`); got != "" {
		t.Errorf("extractNgrokURL unrelated line = %q, want empty", got)
	}
	// Standard ngrok fallback URL.
	if got := extractNgrokURL("Forwarding https://abc123.ngrok-free.app -> http://127.0.0.1:8080"); got != "https://abc123.ngrok-free.app" {
		t.Errorf("extractNgrokURL fallback = %q", got)
	}

	// url-cmd extractor handles trailing punctuation and plain http:// (so VerifyURL rejects cleanly).
	if got := extractURLCmdLine("Preview at https://custom.example.org/app/"); got != "https://custom.example.org/app" {
		t.Errorf("extractURLCmdLine https = %q", got)
	}
	if got := extractURLCmdLine("http://insecure.example.org/"); got != "http://insecure.example.org" {
		t.Errorf("extractURLCmdLine http = %q", got)
	}
}
