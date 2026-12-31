package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	agyplugins "github.com/stanlrt/spindle/internal/harness/agy"
)

func TestAgyLegacyPluginChecks(t *testing.T) {
	// Nil resolver / nil runner emits zero findings.
	if fs := AgyLegacyPluginChecks(nil)(""); len(fs) != 0 {
		t.Fatalf("nil resolver: %+v", fs)
	}
	if fs := AgyLegacyPluginChecks(func() agyplugins.Runner { return nil })(""); len(fs) != 0 {
		t.Fatalf("nil runner: %+v", fs)
	}

	// Enabled superpowers & superpowers-custom produce warnings pointing to legacy-plugins fix.
	run := func(_ context.Context, args ...string) ([]byte, error) {
		return []byte(`[{"name":"superpowers-custom","enabled":true},{"name":"superpowers","enabled":true},{"name":"other","enabled":true}]`), nil
	}
	fs := AgyLegacyPluginChecks(func() agyplugins.Runner { return run })("")
	if len(fs) != 2 {
		t.Fatalf("findings = %+v, want 2", fs)
	}
	for _, f := range fs {
		if !f.Warn || !strings.Contains(f.Text, "spindle doctor --fix legacy-plugins") {
			t.Errorf("unexpected finding: %+v", f)
		}
	}

	// Runner error produces a warning finding.
	errRun := func(_ context.Context, _ ...string) ([]byte, error) { return nil, errors.New("cli failed") }
	fs = AgyLegacyPluginChecks(func() agyplugins.Runner { return errRun })("")
	if len(fs) != 1 || !fs[0].Warn || !strings.Contains(fs[0].Text, "cannot list agy plugins") {
		t.Fatalf("error findings = %+v", fs)
	}
}

func TestCombineLegacyPluginsFix(t *testing.T) {
	claudeNoop := Fix{
		Name: "legacy-plugins",
		Run: func(w io.Writer) error {
			fmt.Fprintln(w, "no legacy plugins enabled")
			return nil
		},
	}
	claudeDisabled := Fix{
		Name: "legacy-plugins",
		Run: func(w io.Writer) error {
			fmt.Fprintln(w, "disabled superpowers@official in /h/.claude/settings.json")
			return nil
		},
	}

	var disabledCalls []string
	agyRun := func(_ context.Context, args ...string) ([]byte, error) {
		if len(args) >= 2 && args[1] == "list" {
			return []byte(`[{"name":"superpowers-custom","enabled":true}]`), nil
		}
		if len(args) >= 3 && args[1] == "disable" {
			disabledCalls = append(disabledCalls, args[2])
			return nil, nil
		}
		return nil, nil
	}

	// Claude had nothing, agy disabled superpowers-custom -> suppresses "no legacy plugins enabled".
	var out bytes.Buffer
	fix := CombineLegacyPluginsFix(claudeNoop, func() agyplugins.Runner { return agyRun })
	if err := fix.Run(&out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "no legacy plugins enabled") || !strings.Contains(out.String(), "disabled superpowers-custom in agy") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
	if len(disabledCalls) != 1 || disabledCalls[0] != "superpowers-custom" {
		t.Fatalf("disabledCalls = %v", disabledCalls)
	}

	// Both Claude and agy disabled plugins -> both lines printed.
	out.Reset()
	fixBoth := CombineLegacyPluginsFix(claudeDisabled, func() agyplugins.Runner { return agyRun })
	if err := fixBoth.Run(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "superpowers@official") || !strings.Contains(out.String(), "disabled superpowers-custom in agy") {
		t.Fatalf("unexpected combined output:\n%s", out.String())
	}

	// Neither had anything -> preserves "no legacy plugins enabled".
	out.Reset()
	fixEmpty := CombineLegacyPluginsFix(claudeNoop, func() agyplugins.Runner { return nil })
	if err := fixEmpty.Run(&out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "no legacy plugins enabled" {
		t.Fatalf("empty output = %q", out.String())
	}
}
