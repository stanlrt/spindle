package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stanlrt/spindle/internal/cli"
)

func TestRunCommandsAreRegistered(t *testing.T) {
	for _, name := range []string{"start", "next", "done", "check", "new", "plan", "ask", "check-ask", "status", "wait", "serve", "task", "hook", "init", "session"} {
		if _, ok := cli.Lookup(name); !ok {
			t.Errorf("command %s is not registered", name)
		}
	}
	var out, errb bytes.Buffer
	if code := cli.Main(context.Background(), []string{"plan"}, &out, &errb); code != 2 {
		t.Errorf("plan without subcommand: exit %d", code)
	}
	if code := cli.Main(context.Background(), []string{"new", "Bad Type", "x"}, &out, &errb); code != 2 {
		t.Errorf("new with a bad type: exit %d", code)
	}
}
