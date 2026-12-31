package doctor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	agyplugins "github.com/stanlrt/spindle/internal/harness/agy"
)

const agyPluginTimeout = 5 * time.Second

// AgyLegacyPluginChecks inspects installed `agy` plugins via resolveRun and
// warns on any enabled legacy superpowers / superpowers-custom plugin. When
// resolveRun or its returned Runner is nil (`agy` not installed on PATH), it
// emits no findings and spawns no process.
func AgyLegacyPluginChecks(resolveRun func() agyplugins.Runner) Check {
	return func(string) []Finding {
		if resolveRun == nil {
			return nil
		}
		run := resolveRun()
		if run == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agyPluginTimeout)
		defer cancel()
		enabled, err := agyplugins.ListLegacyEnabled(ctx, run)
		if err != nil {
			return []Finding{{Warn: true, Text: "cannot list agy plugins: " + err.Error()}}
		}
		var out []Finding
		for _, name := range enabled {
			out = append(out, Finding{
				Warn: true,
				Text: fmt.Sprintf("agy plugin %s is enabled; spindle replaces it. Disable it: spindle doctor --fix legacy-plugins (or %s plugin disable %s)",
					name, agyplugins.CLI, name),
			})
		}
		return out
	}
}

// CombineLegacyPluginsFix wraps claudeFix with `agy` legacy-plugin disabling
// under the single fix name "legacy-plugins".
func CombineLegacyPluginsFix(claudeFix Fix, resolveAgy func() agyplugins.Runner) Fix {
	return Fix{
		Name:    claudeFix.Name,
		Summary: "disable conflicting legacy superpowers plugins in harness settings",
		Run: func(w io.Writer) error {
			var claudeOut bytes.Buffer
			if err := claudeFix.Run(&claudeOut); err != nil {
				return err
			}
			var agyDisabled []string
			var agyRun agyplugins.Runner
			if resolveAgy != nil {
				agyRun = resolveAgy()
			}
			if agyRun != nil {
				ctx, cancel := context.WithTimeout(context.Background(), agyPluginTimeout)
				var err error
				agyDisabled, err = agyplugins.DisableLegacyPlugins(ctx, agyRun)
				cancel()
				if err != nil {
					if s := claudeOut.String(); s != "" && strings.TrimSpace(s) != "no legacy plugins enabled" {
						_, _ = io.WriteString(w, s)
					}
					return err
				}
			}
			if len(agyDisabled) == 0 {
				_, _ = io.WriteString(w, claudeOut.String())
				return nil
			}
			if s := claudeOut.String(); s != "" && strings.TrimSpace(s) != "no legacy plugins enabled" {
				_, _ = io.WriteString(w, s)
			}
			fmt.Fprintf(w, "disabled %s in %s\n", strings.Join(agyDisabled, ", "), agyplugins.CLI)
			return nil
		},
	}
}
