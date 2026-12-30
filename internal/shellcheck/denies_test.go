package shellcheck

import (
	"strings"
	"testing"
)

func TestPipesSpindleOutput(t *testing.T) {
	yes := []string{
		`spindle next | head -5`,
		`spindle status | tail -n 3`,
		`spindle next |& grep x`,
		`spindle status | sed -n 1p`,
		`spindle next | awk '{print $1}'`,
		`spindle next | cut -c1-20`,
		`spindle next | less`,
		`spindle status | more`,
		`cd x && /usr/bin/spindle next | head`,
		`sh -c 'spindle next | head'`,
		`bash -lc "sh -c 'spindle status | tail'"`,
		`echo $(spindle next | head -1)`,
		`FOO=1 spindle next | sudo head`,
		"spindle next 2>&1 | head",
		`> /tmp/o spindle next | head`,
		`spindle next | 2> /dev/null head`,
		`2>/dev/null spindle status | tail`,
		`spindle next | cat | head`,
		`spindle status | tee x | tail`,
		`{ spindle next; } | head`,
		`( spindle next ) | head`,
		`head <(spindle next)`,
		`spindle next > >(head -3)`,
		`{ { spindle next; }; true; } | head`,
		`( (( 1 )); spindle next ) | tail`,
		`{ spindle next; } 2>&1 | head`,
		`( spindle next ) 2>&1 | head`,
		`( spindle next ) > /tmp/o | head`,
		`( case x in a) true;; esac; spindle next; true ) | head`,
		`( a=(1 2); spindle next; true ) | head`,
		`( f() { true; }; spindle next; true ) | head`,
		`head<(spindle next)`,
		`cat <(spindle next) | head`,
		`spindle next 1> >(head -3)`,
		`! ( spindle next; true ) | head`,
		`time ( spindle next; true ) | head`,
		`! { spindle next; true; } | head`,
	}
	for _, c := range yes {
		if got, err := PipesSpindleOutput(c); err != nil || !got {
			t.Errorf("PipesSpindleOutput(%q) = %v, %v; want true", c, got, err)
		}
	}
	no := []string{
		`spindle next`,
		`spindle status && head x`,
		`spindle next || head x`,
		`spindle next; head x`,
		`echo "spindle next | head"`,
		`echo 'spindle status | tail'`,
		`sh -c 'echo "spindle next | head"'`,
		`spindle jobs | head`,
		`spindle logs j | tail -20`,
		`git log | head`,
		`spindle next | wc -l`,
		`spindle next > out && head out`,
		`> /tmp/o spindle next | wc -l`,
		`spindle next | cat | wc -l`,
		`{ spindle jobs; } | head`,
		`cat <(spindle next)`,
		`{ spindle next; }; head x`,
		`echo "{ spindle next; } | head"`,
		`head '<(spindle next)'`,
		`{ spindle next | cat; } | wc -l`,
		`( spindle next ); ( head x )`,
		`head <(echo $(spindle next))`,
		`cat <(spindle next) | wc -l`,
		`( case x in a) true;; esac; spindle jobs; true ) | head`,
		`{ spindle jobs; } 2>&1 | head`,
		`( spindle next; true ); X=1 | head`,
		`{ spindle next; true; }; > f | head`,
		`( spindle next; true ) && head x | cat`,
		``,
	}
	for _, c := range no {
		if got, err := PipesSpindleOutput(c); err != nil || got {
			t.Errorf("PipesSpindleOutput(%q) = %v, %v; want false", c, got, err)
		}
	}
	if _, err := PipesSpindleOutput(`spindle next | head 'x`); err == nil {
		t.Error("want a parse error")
	}
}

func TestIsSpindleWait(t *testing.T) {
	for _, c := range []string{`spindle wait j1`, `spindle wait j1 j2`, `/usr/bin/spindle wait j1 &`, `spindle wait a; spindle wait b`} {
		if !IsSpindleWait(c) {
			t.Errorf("IsSpindleWait(%q) = false", c)
		}
	}
	for _, c := range []string{``, `spindle next`, `sleep 5`, `spindle wait j1; sleep 5`, `echo spindle wait`, `spindle wait 'x`} {
		if IsSpindleWait(c) {
			t.Errorf("IsSpindleWait(%q) = true", c)
		}
	}
}

func TestRefusal(t *testing.T) {
	runStep := `spindle run --step task-1/implement -- go test ./...`
	tests := []struct {
		name string
		call Call
		want string // substring of the message, "" for allowed
	}{
		{"flock", Call{Command: "flock /tmp/x true"}, "raw flock"},
		{"subagent background", Call{Command: runStep, Background: true, Subagent: true, AgentKnown: true}, "spindle run --step <step>"},
		{"subagent watcher", Call{Command: "tail -f log", Watcher: true, Subagent: true, AgentKnown: true}, "spindle wait <job>"},
		{"subagent background wait", Call{Command: "spindle wait j1", Background: true, Subagent: true, AgentKnown: true}, "spindle run --step"},
		{"unknown caller background", Call{Command: "sleep 100", Background: true}, "spindle run --step"},
		{"unknown caller watcher", Call{Command: "tail -f log", Watcher: true}, "spindle run --step"},
		{"controller background", Call{Command: "sleep 100", Background: true, AgentKnown: true}, ""},
		{"controller watcher", Call{Command: "tail -f log", Watcher: true, AgentKnown: true}, ""},
		{"controller background wait", Call{Command: "spindle wait j1", Background: true, AgentKnown: true}, ""},
		{"unknown caller background wait", Call{Command: "spindle wait j1", Background: true}, ""},
		{"foreground subagent", Call{Command: "go build ./...", Subagent: true, AgentKnown: true}, ""},
		{"foreground unknown", Call{Command: "go build ./..."}, ""},
		{"piped next", Call{Command: "spindle next | head -3", AgentKnown: true}, "spindle output is short; run it whole"},
		{"piped status subagent", Call{Command: "spindle status |& tail", Subagent: true, AgentKnown: true}, "run it whole"},
		{"whole next", Call{Command: "spindle next", AgentKnown: true}, ""},
		{"unparsable", Call{Command: "spindle next | head 'x"}, ""},
	}
	for _, tt := range tests {
		got := refusal(tt.call)
		if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: refusal = %q, want substring %q", tt.name, got, tt.want)
		}
	}
}

func TestCallDecoder(t *testing.T) {
	saved := decoders
	t.Cleanup(func() { decoders = saved })
	decoders = nil
	RegisterCallDecoder(func(p []byte) (Call, bool) {
		if string(p) == "bg" {
			return Call{Command: "sleep 9", Background: true, Subagent: true, AgentKnown: true}, true
		}
		return Call{}, false
	})
	RegisterCallDecoder(func(p []byte) (Call, bool) {
		return Call{Command: "legacy " + string(p)}, string(p) == "old"
	})
	if got := decodeCall([]byte("bg")); got != (Call{Command: "sleep 9", Background: true, Subagent: true, AgentKnown: true}) {
		t.Errorf("decodeCall(bg) = %+v", got)
	}
	if got := decodeCall([]byte("old")); got != (Call{Command: "legacy old"}) {
		t.Errorf("decodeCall(old) = %+v", got)
	}
	if got := decodeCall([]byte("raw")); got != (Call{Command: "raw"}) {
		t.Errorf("decodeCall(raw) = %+v", got)
	}
}

func TestCheckShellDenies(t *testing.T) {
	saved := decoders
	t.Cleanup(func() { decoders = saved })
	decoders = nil
	RegisterCallDecoder(func(p []byte) (Call, bool) {
		cmd, ok := strings.CutPrefix(string(p), "sub:")
		return Call{Command: cmd, Background: true, Subagent: true, AgentKnown: true}, ok
	})
	if code, msg := runCheck(t, newRepo(t, false), "sub:go test ./..."); code != 2 || !strings.Contains(msg, "spindle wait <job>") {
		t.Errorf("active run: code %d msg %q", code, msg)
	}
	if code, msg := runCheck(t, newRepo(t, true), "sub:go test ./..."); code != 0 || msg != "" {
		t.Errorf("finished run: code %d msg %q", code, msg)
	}
	if code, msg := runCheck(t, newRepo(t, false), "spindle next | head"); code != 2 || msg != pipeMessage+"\n" {
		t.Errorf("pipe: code %d msg %q", code, msg)
	}
}
