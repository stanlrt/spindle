package main

import (
	"os"
	"os/exec"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/doctor"
	agyplugins "github.com/stanlrt/spindle/internal/harness/agy"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/session"
	"github.com/stanlrt/spindle/internal/statusline"
)

// agyDoctorRunner resolves the `agy` CLI runner lazily at doctor execution
// time (and can be replaced in tests without invoking the host `agy` binary).
var agyDoctorRunner = func() agyplugins.Runner {
	return agyplugins.DefaultRunner(nil)
}

func init() {
	home, _ := os.UserHomeDir()
	exe, _ := os.Executable()
	cli.Register(doctor.DoctorCommand(
		[]doctor.Check{
			claudecode.DoctorChecks(os.Getenv, home, exe, hasWrappedStatusline, statusline.StatuslineEmbedded),
			doctor.AgyLegacyPluginChecks(func() agyplugins.Runner { return agyDoctorRunner() }),
			doctor.AgyStatuslineChecks(os.Getenv, home, exec.LookPath),
			doctor.CodexStatuslineChecks(os.Getenv, home, exec.LookPath),
			doctor.SkillsChecks(home),
			doctor.TaskGraphChecks(doctor.TaskGraphOptions{
				Harnesses: func() map[string]session.Harness { return taskOptions.Harnesses },
			}),
		},
		[]doctor.Fix{
			claudecode.RefreshFix(os.Getenv, home),
			doctor.CombineLegacyPluginsFix(claudecode.LegacyPluginsFix(os.Getenv, home), func() agyplugins.Runner { return agyDoctorRunner() }),
			doctor.SkillsFix(home),
		}))
}

// hasWrappedStatusline reports whether the spindle user config stores a
// wrapped statusline for settings. An unreadable user file counts as stored,
// so doctor does not blame a missing entry it could not read.
func hasWrappedStatusline(settings string) bool {
	_, ok, err := statusline.WrappedCommand(settings)
	return ok || err != nil
}
