package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stanlrt/spindle/internal/cli"
)

func TestV2CommandsAreRegistered(t *testing.T) {
	for _, name := range []string{"serve", "task", "hook", "status", "statusline", "ledger", "init", "install", "doctor", "session", "gate", "preview", "__supervise"} {
		if _, ok := cli.Lookup(name); !ok {
			t.Errorf("command %s is not registered", name)
		}
	}
	for _, retired := range []string{"start", "next", "done", "check", "new", "plan", "ask", "check-ask", "check-shell", "wait", "run", "jobs", "batches", "brief", "models", "snapshot", "template", "bench", "review-package", "instruction-files"} {
		if _, ok := cli.Lookup(retired); ok {
			t.Errorf("retired V1 command %s is still registered", retired)
		}
	}
	var out, errb bytes.Buffer
	if code := cli.Main(context.Background(), []string{"task"}, &out, &errb); code != 2 {
		t.Errorf("task without subcommand: exit %d", code)
	}
}
