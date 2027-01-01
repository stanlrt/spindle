package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// DirInfo holds validated metadata about a preview directory.
type DirInfo struct {
	CanonicalDir string
	Files        []string
	Target       string
	Marker       string
}

// ValidateDir verifies that dir exists, is a real directory (not a symlink),
// and contains at least one non-empty .html file. It returns the sorted list of
// relative .html paths, the verification target (index.html if present, else
// the first sorted .html file), and a unique non-empty body marker extracted
// from the target file's first maxVerifyBodyBytes.
func ValidateDir(dir string) (*DirInfo, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("preview directory path is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve preview directory %q: %w", dir, err)
	}
	lfi, err := os.Lstat(abs)
	if err != nil {
		return nil, fmt.Errorf("preview directory %q: %w", dir, err)
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("preview directory %q must be a real directory, not a symlink", dir)
	}
	if !lfi.IsDir() {
		return nil, fmt.Errorf("preview path %q is not a directory", dir)
	}

	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve preview directory %q: %w", dir, err)
	}

	var files []string
	err = filepath.WalkDir(canonical, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == canonical {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		// Never follow symlinks that could escape canonical.
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(name), ".html") {
			return nil
		}
		rel, err := filepath.Rel(canonical, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan preview directory %q: %w", dir, err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("preview directory %q contains no .html files", dir)
	}
	sort.Strings(files)

	target := files[0]
	for _, f := range files {
		if f == "index.html" {
			target = f
			break
		}
	}

	raw, err := readPrefix(filepath.Join(canonical, filepath.FromSlash(target)), maxVerifyBodyBytes)
	if err != nil {
		return nil, fmt.Errorf("read target HTML %q: %w", target, err)
	}
	marker := ExtractMarker(raw)
	if marker == "" {
		return nil, fmt.Errorf("target HTML %q has no non-whitespace content", target)
	}

	return &DirInfo{
		CanonicalDir: canonical,
		Files:        files,
		Target:       target,
		Marker:       marker,
	}, nil
}

func readPrefix(filePath string, limit int64) ([]byte, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}

var boilerplateLines = map[string]bool{
	"<!doctype html>": true,
	"<html>":          true,
	"</html>":         true,
	"<head>":          true,
	"</head>":         true,
	"<body>":          true,
	"</body>":         true,
	"<main>":          true,
	"</main>":         true,
	"<div>":           true,
	"</div>":          true,
	"<style>":         true,
	"</style>":        true,
	"<script>":        true,
	"</script>":       true,
}

const maxMarkerBytes = 128

// ExtractMarker selects a distinctive, non-empty substring that occurs verbatim
// in the first maxVerifyBodyBytes of html so end-to-end verification
// distinguishes the mockup from tunnel warning, error, or interstitial pages.
func ExtractMarker(html []byte) string {
	if len(html) > maxVerifyBodyBytes {
		html = html[:maxVerifyBodyBytes]
	}
	trimmedAll := bytes.TrimSpace(html)
	if len(trimmedAll) == 0 {
		return ""
	}

	// Prefer a non-empty <title>...</title> tag using ASCII-only case-insensitive
	// matching so byte offsets remain 1:1 with the raw bytes even around multi-byte
	// Unicode characters such as İ or K.
	if title := extractTitleTag(html); title != "" {
		return truncateUTF8(title, maxMarkerBytes)
	}

	// Otherwise pick the longest non-boilerplate trimmed line.
	best := ""
	fallback := ""
	for _, rawLine := range bytes.Split(html, []byte("\n")) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		s := string(line)
		if fallback == "" {
			fallback = s
		}
		low := strings.ToLower(s)
		if boilerplateLines[low] || strings.HasPrefix(low, "<meta ") || strings.HasPrefix(low, "<html ") {
			continue
		}
		if len(s) > len(best) {
			best = s
		}
	}
	if best != "" {
		return truncateUTF8(best, maxMarkerBytes)
	}
	if fallback != "" {
		return truncateUTF8(fallback, maxMarkerBytes)
	}
	return truncateUTF8(string(trimmedAll), maxMarkerBytes)
}

func extractTitleTag(html []byte) string {
	const openNeedle = "<title"
	const closeNeedle = "</title>"

	for pos := 0; pos < len(html); {
		rel := indexASCIICaseInsensitive(html[pos:], openNeedle)
		if rel < 0 {
			return ""
		}
		start := pos + rel
		after := start + len(openNeedle)
		if after >= len(html) {
			return ""
		}
		// Require '>' or ASCII whitespace right after "<title" so "<titlebar>"
		// never falsely matches.
		next := html[after]
		if next != '>' && !isASCIIWhitespace(next) {
			pos = after
			continue
		}
		openEndRel := bytes.IndexByte(html[after:], '>')
		if openEndRel < 0 {
			return ""
		}
		contentStart := after + openEndRel + 1
		closeRel := indexASCIICaseInsensitive(html[contentStart:], closeNeedle)
		if closeRel < 0 {
			return ""
		}
		closePos := contentStart + closeRel
		if len(bytes.TrimSpace(html[contentStart:closePos])) > 0 {
			return string(html[start : closePos+len(closeNeedle)])
		}
		pos = closePos + len(closeNeedle)
	}
	return ""
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\f'
}

// indexASCIICaseInsensitive finds the first occurrence of lowercase ASCII
// needle in b with 1:1 byte offsets.
func indexASCIICaseInsensitive(b []byte, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 {
		return 0
	}
	if n > len(b) {
		return -1
	}
	limit := len(b) - n
	for i := 0; i <= limit; i++ {
		matched := true
		for j := 0; j < n; j++ {
			c := b[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	if n == 0 {
		return s[:maxBytes]
	}
	return s[:n]
}

// Server serves static files from a single directory strictly on 127.0.0.1.
type Server struct {
	ln           net.Listener
	httpSrv      *http.Server
	root         *os.Root
	port         int
	canonicalDir string
	lastReq      atomic.Int64
	errCh        chan error
	closeOnce    sync.Once
}

// StartServer binds an ephemeral port on 127.0.0.1 and serves static files
// strictly contained inside canonicalDir.
func StartServer(canonicalDir string) (*Server, error) {
	root, err := os.OpenRoot(canonicalDir)
	if err != nil {
		return nil, fmt.Errorf("open preview root %q: %w", canonicalDir, err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("listen on 127.0.0.1:0: %w", err)
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		_ = root.Close()
		return nil, fmt.Errorf("unexpected listener address %T", ln.Addr())
	}

	s := &Server{
		ln:           ln,
		root:         root,
		port:         addr.Port,
		canonicalDir: canonicalDir,
		errCh:        make(chan error, 1),
	}
	s.lastReq.Store(time.Now().UnixNano())

	// Use os.Root's FS via http.FileServerFS so the OS enforces containment
	// (preventing both ../ traversal and symlink escape outside canonicalDir).
	fileHandler := http.FileServerFS(root.FS())
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.lastReq.Store(time.Now().UnixNano())
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if hasTraversalSegment(r.URL.Path) || hasTraversalSegment(r.URL.RawPath) ||
			strings.ContainsRune(r.URL.Path, '\\') || strings.ContainsRune(r.URL.RawPath, '\\') {
			http.NotFound(w, r)
			return
		}

		cleaned := path.Clean("/" + r.URL.Path)
		if hasHiddenSegment(cleaned) || hasHiddenSegment(r.URL.Path) {
			http.NotFound(w, r)
			return
		}

		if r.URL.Path != "/" {
			if strings.HasSuffix(r.URL.Path, "/") && cleaned != "/" {
				cleaned += "/"
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = cleaned
			r2.URL.RawPath = ""
			fileHandler.ServeHTTP(w, r2)
			return
		}
		fileHandler.ServeHTTP(w, r)
	})

	s.httpSrv = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		err := s.httpSrv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.errCh <- err
		}
		close(s.errCh)
	}()

	return s, nil
}

func hasTraversalSegment(p string) bool {
	if p == "" {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || strings.EqualFold(seg, "%2e%2e") ||
			strings.EqualFold(seg, ".%2e") || strings.EqualFold(seg, "%2e.") {
			return true
		}
	}
	return false
}

func hasHiddenSegment(p string) bool {
	if p == "" {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// Port returns the ephemeral TCP port bound on 127.0.0.1.
func (s *Server) Port() int {
	return s.port
}

// BaseURL returns the local loopback base URL (http://127.0.0.1:<port>).
func (s *Server) BaseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.port)
}

// LastActivity returns the timestamp of the most recent HTTP request (or server
// start if no request has arrived yet).
func (s *Server) LastActivity() time.Time {
	return time.Unix(0, s.lastReq.Load())
}

// Err returns a channel that receives an error if the HTTP server exits
// unexpectedly and is closed once Serve returns.
func (s *Server) Err() <-chan error {
	return s.errCh
}

// Close gracefully shuts down the HTTP server and closes the root handle.
func (s *Server) Close(ctx context.Context) error {
	var retErr error
	s.closeOnce.Do(func() {
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
		}
		if err := s.httpSrv.Shutdown(ctx); err != nil {
			_ = s.httpSrv.Close()
			retErr = err
		}
		if err := s.root.Close(); err != nil && retErr == nil {
			retErr = err
		}
	})
	return retErr
}
