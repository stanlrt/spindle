package preview

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestVerifyURL_ValidTLSAndMarker(t *testing.T) {
	const marker = "<title>Checkout Mockup v1</title>"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><head>" + marker + "</head><body>ok</body></html>"))
	}))
	defer srv.Close()

	err := VerifyURL(context.Background(), srv.URL+"/index.html", marker, VerifyOptions{
		RequireHTTPS:   true,
		Timeout:        2 * time.Second,
		InitialBackoff: 10 * time.Millisecond,
		Client:         srv.Client(),
	})
	if err != nil {
		t.Fatalf("VerifyURL failed on valid TLS response: %v", err)
	}
}

func TestVerifyURL_RejectsPlainHTTPWhenHTTPSRequired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<title>Mock</title>"))
	}))
	defer srv.Close()

	err := VerifyURL(context.Background(), srv.URL+"/index.html", "<title>Mock</title>", VerifyOptions{
		RequireHTTPS:   true,
		Timeout:        500 * time.Millisecond,
		InitialBackoff: 10 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("expected https scheme error, got: %v", err)
	}
}

func TestVerifyURL_WrongContentTypeFails(t *testing.T) {
	for _, ct := range []string{"text/plain; charset=utf-8", "text/html-fake", "application/json"} {
		t.Run(ct, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				_, _ = w.Write([]byte("<title>Mock</title>"))
			}))
			defer srv.Close()

			err := VerifyURL(context.Background(), srv.URL+"/index.html", "<title>Mock</title>", VerifyOptions{
				RequireHTTPS:   true,
				Timeout:        300 * time.Millisecond,
				InitialBackoff: 50 * time.Millisecond,
				MaxBackoff:     100 * time.Millisecond,
				Client:         srv.Client(),
			})
			if err == nil || !strings.Contains(err.Error(), "Content-Type") {
				t.Fatalf("Content-Type %q: expected failure, got: %v", ct, err)
			}
		})
	}
}

func TestVerifyURL_InterstitialHTMLWithoutMarkerFails(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><head><title>Tunnel Warning</title></head><body>Click to continue</body></html>"))
	}))
	defer srv.Close()

	err := VerifyURL(context.Background(), srv.URL+"/index.html", "<title>Real Mockup</title>", VerifyOptions{
		RequireHTTPS:   true,
		Timeout:        300 * time.Millisecond,
		InitialBackoff: 50 * time.Millisecond,
		MaxBackoff:     100 * time.Millisecond,
		Client:         srv.Client(),
	})
	if err == nil || !strings.Contains(err.Error(), "marker") {
		t.Fatalf("expected missing marker error, got: %v", err)
	}
}

func TestVerifyURL_UntrustedSelfSignedTLSCertFailsStrictly(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<title>Self Signed</title>"))
	}))
	defer srv.Close()

	// Use default strict TLS client (Client: nil), which MUST reject self-signed certs.
	start := time.Now()
	err := VerifyURL(context.Background(), srv.URL+"/index.html", "<title>Self Signed</title>", VerifyOptions{
		RequireHTTPS:   true,
		Timeout:        3 * time.Second,
		InitialBackoff: 50 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("expected strict TLS verification to reject self-signed certificate")
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("expected x509 certificate error to fail fast without waiting full timeout; took %s (err=%v)", time.Since(start), err)
	}
}

func TestVerifyURL_RejectsHTTPSDowngradeRedirect(t *testing.T) {
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<title>Downgraded</title>"))
	}))
	defer httpSrv.Close()

	httpsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, httpSrv.URL+"/index.html", http.StatusFound)
	}))
	defer httpsSrv.Close()

	start := time.Now()
	err := VerifyURL(context.Background(), httpsSrv.URL+"/index.html", "<title>Downgraded</title>", VerifyOptions{
		RequireHTTPS:   true,
		Timeout:        3 * time.Second,
		InitialBackoff: 50 * time.Millisecond,
		Client:         httpsSrv.Client(),
	})
	if err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected redirect downgrade error, got: %v", err)
	}
	if time.Since(start) > 1*time.Second {
		t.Errorf("expected redirect downgrade to fail fast without retrying; took %s", time.Since(start))
	}
}

func TestVerifyURL_RetriesAfterTransient502(t *testing.T) {
	const marker = "<title>Warming Up Mock</title>"
	var attempts atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 3 {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><head>" + marker + "</head><body>ready</body></html>"))
	}))
	defer srv.Close()

	err := VerifyURL(context.Background(), srv.URL+"/index.html", marker, VerifyOptions{
		RequireHTTPS:   true,
		Timeout:        2 * time.Second,
		InitialBackoff: 15 * time.Millisecond,
		MaxBackoff:     30 * time.Millisecond,
		Client:         srv.Client(),
	})
	if err != nil {
		t.Fatalf("expected retry to succeed after transient 502s, got: %v", err)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
}
