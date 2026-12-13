// Package fuzz drives the engine with random scripts
// and checks the spec invariants after every pass. Only tests import it.
package fuzz

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// corpusHeader is the first line of a go fuzz corpus file.
const corpusHeader = "go test fuzz v1"

// Source turns a byte script into bounded random choices. Reads past the
// end of the script yield zero and do not count toward Used.
type Source struct {
	script []byte
	pos    int
}

// NewSource returns a Source reading from script.
func NewSource(script []byte) *Source {
	return &Source{script: script}
}

// Intn returns a value in [0, n). It returns 0 when n <= 0.
// For n <= 256 it consumes one byte; otherwise two (big endian).
func (s *Source) Intn(n int) int {
	if n <= 0 {
		return 0
	}
	if n <= 256 {
		return int(s.read(1)) % n
	}
	return int(s.read(2)) % n
}

// Chance reports true with roughly percent-in-100 probability.
func (s *Source) Chance(percent int) bool {
	return s.Intn(100) >= 100-percent
}

// Used returns the number of script bytes consumed so far.
func (s *Source) Used() int {
	return s.pos
}

// read consumes size bytes as a big-endian integer. Bytes past the end
// read as zero and do not advance the position.
func (s *Source) read(size int) int {
	v := 0
	for i := 0; i < size; i++ {
		var b byte
		if s.pos < len(s.script) {
			b = s.script[s.pos]
			s.pos++
		}
		v = v<<8 | int(b)
	}
	return v
}

// Script returns n pseudo-random bytes derived from seed.
func Script(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, 0x5eed))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint64())
	}
	return b
}

// Budget returns the number of seeds and the time limit for a run.
// short selects shortSeeds instead of seeds. A non-empty SPINDLE_FUZZ_SEEDS
// (decimal) overrides the count, and SPINDLE_FUZZ_BUDGET (time.ParseDuration)
// sets the limit. Malformed values keep the default.
func Budget(seeds, shortSeeds int, short bool) (n int, limit time.Duration) {
	n = seeds
	if short {
		n = shortSeeds
	}
	if v := os.Getenv("SPINDLE_FUZZ_SEEDS"); v != "" {
		if k, err := strconv.Atoi(v); err == nil {
			n = k
		}
	}
	if v := os.Getenv("SPINDLE_FUZZ_BUDGET"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			limit = d
		}
	}
	return n, limit
}

// ReadCorpus reads a go fuzz corpus file holding a single []byte value.
func ReadCorpus(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 2 || lines[0] != corpusHeader {
		return nil, fmt.Errorf("fuzz: %s: not a %q corpus file", path, corpusHeader)
	}
	const prefix, suffix = "[]byte(", ")"
	line := lines[1]
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
		return nil, errors.New("fuzz: " + path + ": value is not []byte(...)")
	}
	quoted := line[len(prefix) : len(line)-len(suffix)]
	val, err := strconv.Unquote(quoted)
	if err != nil {
		return nil, fmt.Errorf("fuzz: %s: bad quoted value: %w", path, err)
	}
	return []byte(val), nil
}

// WriteCorpus writes script to path in go's corpus format, creating parent
// directories as needed.
func WriteCorpus(path string, script []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	body := corpusHeader + "\n[]byte(" + strconv.Quote(string(script)) + ")\n"
	return os.WriteFile(path, []byte(body), 0o644)
}
