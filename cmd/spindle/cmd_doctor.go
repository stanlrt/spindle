package main

import (
	"os"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/doctor"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
	"github.com/stanlrt/spindle/internal/session"
)

func init() {
	home, _ := os.UserHomeDir()
	exe, _ := os.Executable()
	cli.Register(doctor.DoctorCommand(
		[]doctor.Check{
			claudecode.DoctorChecks(os.Getenv, home, exe, hasWrappedStatusline, config.StatuslineEmbedded),
			doctor.TaskGraphChecks(doctor.TaskGraphOptions{
				Harnesses: func() map[string]session.Harness { return taskOptions.Harnesses },
			}),
		},
		[]doctor.Fix{claudecode.RefreshFix(os.Getenv, home)}))
}

// hasWrappedStatusline reports whether the spindle user config stores a
// wrapped statusline for settings. An unreadable user file counts as stored,
// so doctor does not blame a missing entry it could not read.
func hasWrappedStatusline(settings string) bool {
	_, ok, err := config.WrappedCommand(settings)
	return ok || err != nil
}
