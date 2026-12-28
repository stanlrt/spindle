package fake

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// marked lists the live processes that carry the mark in their environment.
// Every process that a fake started inherits it, also one that left its
// process group.
func marked(mark string) []leftover {
	files, _ := filepath.Glob("/proc/[0-9]*/environ")
	var out []leftover
	for _, file := range files {
		env, err := os.ReadFile(file)
		if err != nil || !bytes.Contains(append([]byte{0}, env...), []byte("\x00"+markEnv+"="+mark)) {
			continue
		}
		dir := filepath.Dir(file)
		pid, err := strconv.Atoi(filepath.Base(dir))
		if err != nil {
			continue
		}
		args, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
		out = append(out, leftover{pid, fmt.Sprintf("%d: %s", pid, strings.ReplaceAll(string(args), "\x00", " "))})
	}
	return out
}
