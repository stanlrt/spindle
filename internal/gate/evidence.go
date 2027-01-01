package gate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/stanlrt/spindle/internal/atomicfile"
	"github.com/stanlrt/spindle/internal/gitx"
)

const evidenceDirName = "evidence"

var capabilityNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ErrDirtyWorktree is returned when `spindle gate evidence` runs in a working
// tree with uncommitted or untracked changes outside `.spindle/`.
var ErrDirtyWorktree = errors.New("working tree has uncommitted changes")

// EvidenceRefusal marks a user/builder usage or input validation failure when
// recording evidence (exit code 2 in the CLI).
type EvidenceRefusal struct {
	Err error
}

func (e *EvidenceRefusal) Error() string { return e.Err.Error() }
func (e *EvidenceRefusal) Unwrap() error { return e.Err }

// ScreenshotEvidence records one verified regular image file captured during
// live verification.
type ScreenshotEvidence struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// EvidenceReceipt is a tamper-proof verification receipt stored under
// <git-common-dir>/spindle/evidence/<tree-sha>-<capability>.json binding
// verification evidence to a clean git tree SHA.
type EvidenceReceipt struct {
	TreeSHA       string               `json:"tree_sha"`
	Commit        string               `json:"commit"`
	Capability    string               `json:"capability"`
	URL           string               `json:"url"`
	ConsoleErrors int                  `json:"console_errors"`
	NetworkErrors int                  `json:"network_errors"`
	Screenshots   []ScreenshotEvidence `json:"screenshots,omitempty"`
	Note          string               `json:"note,omitempty"`
	RecordedAt    time.Time            `json:"recorded_at"`
}

// EvidenceRequest supplies the arguments to RecordEvidence.
type EvidenceRequest struct {
	Capability    string
	URL           string
	ConsoleErrors int
	NetworkErrors int
	Screenshots   []string
	Note          string
	Now           func() time.Time
}

// ValidCapabilityName reports whether name is a valid kebab-case capability
// identifier (1..60 characters).
func ValidCapabilityName(name string) bool {
	return len(name) > 0 && len(name) <= 60 && capabilityNamePattern.MatchString(name)
}

// IsFullHexSHA reports whether s is a 40-char (SHA-1) or 64-char (SHA-256) hex
// git object ID.
func IsFullHexSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// EvidenceReceiptPath returns the receipt path inside spindleDir for treeSHA
// and capability.
func EvidenceReceiptPath(spindleDir, treeSHA, capability string) string {
	return filepath.Join(spindleDir, evidenceDirName, treeSHA+"-"+capability+".json")
}

// Passed reports whether the receipt has zero console and network errors and a
// non-empty URL and tree/capability binding.
func (r EvidenceReceipt) Passed() bool {
	return IsFullHexSHA(r.TreeSHA) && ValidCapabilityName(r.Capability) &&
		strings.TrimSpace(r.URL) != "" && r.ConsoleErrors == 0 && r.NetworkErrors == 0
}

// isSHA256Hex reports whether s is a 64-character hexadecimal SHA-256 digest.
func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// ValidBrowser reports whether r is a passing browser evidence receipt with at
// least one valid, verified screenshot entry.
func (r EvidenceReceipt) ValidBrowser() bool {
	return r.Passed() && r.Capability == "browser" && len(r.VerificationProblems()) == 0
}

// VerificationProblems returns human-readable reasons why r fails verification,
// or nil when it passes.
func (r EvidenceReceipt) VerificationProblems() []string {
	var out []string
	if strings.TrimSpace(r.URL) == "" {
		out = append(out, "url is empty")
	}
	if r.ConsoleErrors != 0 {
		out = append(out, fmt.Sprintf("console_errors=%d (want 0)", r.ConsoleErrors))
	}
	if r.NetworkErrors != 0 {
		out = append(out, fmt.Sprintf("network_errors=%d (want 0)", r.NetworkErrors))
	}
	if r.Capability == "browser" && len(r.Screenshots) == 0 {
		out = append(out, "no screenshots recorded (at least 1 required)")
	}
	for i, s := range r.Screenshots {
		if strings.TrimSpace(s.Path) == "" || containsControl(s.Path) {
			out = append(out, fmt.Sprintf("screenshot[%d] has invalid path", i))
		}
		if !isSHA256Hex(s.SHA256) {
			out = append(out, fmt.Sprintf("screenshot[%d] has invalid sha256", i))
		}
		if s.Bytes <= 0 {
			out = append(out, fmt.Sprintf("screenshot[%d] has invalid byte count (%d)", i, s.Bytes))
		}
	}
	return out
}

// RecordEvidence verifies that worktreeDir is clean at HEAD, verifies every
// screenshot file, and writes a tamper-proof receipt under
// <spindleDir>/evidence/<tree-sha>-<capability>.json.
func RecordEvidence(ctx context.Context, worktreeDir, spindleDir string, req EvidenceRequest) (EvidenceReceipt, error) {
	if !ValidCapabilityName(req.Capability) {
		return EvidenceReceipt{}, &EvidenceRefusal{Err: fmt.Errorf("invalid --capability %q: must be kebab-case (for example \"browser\")", req.Capability)}
	}
	url := strings.TrimSpace(req.URL)
	if url == "" {
		return EvidenceReceipt{}, &EvidenceRefusal{Err: errors.New("--url is required")}
	}
	if containsControl(url) {
		return EvidenceReceipt{}, &EvidenceRefusal{Err: errors.New("--url must be a single line without control characters")}
	}
	if req.ConsoleErrors < 0 {
		return EvidenceReceipt{}, &EvidenceRefusal{Err: fmt.Errorf("--console-errors must be >= 0 (got %d)", req.ConsoleErrors)}
	}
	if req.NetworkErrors < 0 {
		return EvidenceReceipt{}, &EvidenceRefusal{Err: fmt.Errorf("--network-errors must be >= 0 (got %d)", req.NetworkErrors)}
	}
	note := strings.TrimSpace(req.Note)
	if containsControlExceptNewline(note) {
		return EvidenceReceipt{}, &EvidenceRefusal{Err: errors.New("--note must not contain control characters")}
	}

	commit, treeSHA, err := cleanHeadAndTree(ctx, worktreeDir)
	if err != nil {
		return EvidenceReceipt{}, err
	}

	screenshots := make([]ScreenshotEvidence, 0, len(req.Screenshots))
	for _, rawPath := range req.Screenshots {
		ev, serr := hashScreenshot(worktreeDir, rawPath)
		if serr != nil {
			return EvidenceReceipt{}, &EvidenceRefusal{Err: serr}
		}
		screenshots = append(screenshots, ev)
	}

	nowFn := req.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	rec := EvidenceReceipt{
		TreeSHA:       treeSHA,
		Commit:        commit,
		Capability:    req.Capability,
		URL:           url,
		ConsoleErrors: req.ConsoleErrors,
		NetworkErrors: req.NetworkErrors,
		Screenshots:   screenshots,
		Note:          note,
		RecordedAt:    nowFn().UTC(),
	}

	dir := filepath.Join(spindleDir, evidenceDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return EvidenceReceipt{}, fmt.Errorf("create evidence directory: %w", err)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return EvidenceReceipt{}, err
	}
	data = append(data, '\n')
	fileName := treeSHA + "-" + req.Capability + ".json"
	if err := atomicfile.Write(dir, fileName, data, 0o600); err != nil {
		return EvidenceReceipt{}, fmt.Errorf("write evidence receipt: %w", err)
	}
	return rec, nil
}

// LoadEvidence reads and verifies the evidence receipt for (treeSHA, capability)
// under spindleDir. Returns (zero, false, nil) when no receipt exists.
func LoadEvidence(spindleDir, treeSHA, capability string) (EvidenceReceipt, bool, error) {
	if !IsFullHexSHA(treeSHA) || !ValidCapabilityName(capability) || strings.TrimSpace(spindleDir) == "" {
		return EvidenceReceipt{}, false, nil
	}
	path := EvidenceReceiptPath(spindleDir, treeSHA, capability)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return EvidenceReceipt{}, false, nil
	}
	if err != nil {
		return EvidenceReceipt{}, false, err
	}
	var rec EvidenceReceipt
	if err := json.Unmarshal(data, &rec); err != nil {
		return EvidenceReceipt{}, false, fmt.Errorf("corrupt evidence receipt %s: %w", path, err)
	}
	if rec.TreeSHA != treeSHA || rec.Capability != capability {
		return EvidenceReceipt{}, false, fmt.Errorf("tampered evidence receipt %s: header (%s, %s) does not match (%s, %s)",
			path, rec.TreeSHA, rec.Capability, treeSHA, capability)
	}
	return rec, true, nil
}

func cleanHeadAndTree(ctx context.Context, worktreeDir string) (commit, treeSHA string, err error) {
	repo := &gitx.Repo{
		Root:   worktreeDir,
		Config: []string{"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.sparseCheckout=false", "core.ignoreStat=false"},
	}
	out, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"},
		"status", "--porcelain=v2", "--branch", "-z", "--no-renames",
		"--untracked-files=all", "--ignored=matching", "--ignore-submodules=none")
	if err != nil {
		return "", "", fmt.Errorf("inspect working tree status: %w", err)
	}
	var dirty []string
	for _, row := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if row == "" {
			continue
		}
		kind, rest, _ := strings.Cut(row, " ")
		switch kind {
		case "#":
			if oid, ok := strings.CutPrefix(rest, "branch.oid "); ok {
				commit = strings.TrimSpace(oid)
			}
		case "!":
			trimmed := strings.TrimSuffix(rest, "/")
			if trimmed == ".spindle" || strings.HasPrefix(rest, ".spindle/") {
				continue
			}
			// Other ignored build artifacts (e.g. node_modules, dist, .next)
			// are expected when running a real dev server / browser test!
			continue
		default:
			dirty = append(dirty, row)
		}
	}
	if len(dirty) > 0 {
		return "", "", &EvidenceRefusal{Err: fmt.Errorf("%w; commit or remove uncommitted changes before recording evidence so the receipt binds to the exact committed tree", ErrDirtyWorktree)}
	}
	if !IsFullHexSHA(commit) {
		return "", "", &EvidenceRefusal{Err: errors.New("HEAD has no commit yet; commit your work before recording evidence")}
	}
	lsOut, err := repo.Run(ctx, []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"}, "ls-files", "-v", "-z")
	if err != nil {
		return "", "", fmt.Errorf("inspect git index: %w", err)
	}
	for _, row := range strings.Split(strings.TrimSuffix(string(lsOut), "\x00"), "\x00") {
		if len(row) < 2 {
			continue
		}
		tag := row[0]
		if tag == 'S' || (tag >= 'a' && tag <= 'z') {
			return "", "", &EvidenceRefusal{Err: fmt.Errorf("%w (assume-unchanged or skip-worktree index flags set)", ErrDirtyWorktree)}
		}
	}
	treeSHA, err = repo.Git(ctx, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return "", "", fmt.Errorf("resolve HEAD tree SHA: %w", err)
	}
	if !IsFullHexSHA(treeSHA) {
		return "", "", fmt.Errorf("unexpected tree SHA %q", treeSHA)
	}
	return commit, treeSHA, nil
}

func hashScreenshot(worktreeDir, rawPath string) (ScreenshotEvidence, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return ScreenshotEvidence{}, errors.New("--screenshot path cannot be empty")
	}
	if containsControl(trimmed) {
		return ScreenshotEvidence{}, fmt.Errorf("screenshot %q must not contain control characters", trimmed)
	}
	ext := strings.ToLower(filepath.Ext(trimmed))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp":
	default:
		return ScreenshotEvidence{}, fmt.Errorf("screenshot %q must be a .png, .jpg, .jpeg, or .webp image", trimmed)
	}
	full := trimmed
	if !filepath.IsAbs(full) {
		full = filepath.Join(worktreeDir, full)
	}
	linfo, err := os.Lstat(full)
	if err != nil {
		return ScreenshotEvidence{}, fmt.Errorf("screenshot %q cannot be read: %w", trimmed, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return ScreenshotEvidence{}, fmt.Errorf("screenshot %q must not be a symlink", trimmed)
	}
	if !linfo.Mode().IsRegular() {
		return ScreenshotEvidence{}, fmt.Errorf("screenshot %q is not a regular file", trimmed)
	}
	if linfo.Size() <= 0 {
		return ScreenshotEvidence{}, fmt.Errorf("screenshot %q is empty", trimmed)
	}
	f, err := os.Open(full)
	if err != nil {
		return ScreenshotEvidence{}, fmt.Errorf("screenshot %q cannot be opened: %w", trimmed, err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return ScreenshotEvidence{}, fmt.Errorf("hash screenshot %q: %w", trimmed, err)
	}
	if n <= 0 {
		return ScreenshotEvidence{}, fmt.Errorf("screenshot %q is empty", trimmed)
	}
	return ScreenshotEvidence{
		Path:   filepath.ToSlash(trimmed),
		SHA256: hex.EncodeToString(h.Sum(nil)),
		Bytes:  n,
	}, nil
}

func containsControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) >= 0
}

func containsControlExceptNewline(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') || r == '\u2028' || r == '\u2029'
	}) >= 0
}
