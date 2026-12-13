package main

import (
	"os"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/doctor"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
)

func init() {
	home, _ := os.UserHomeDir()
	exe, _ := os.Executable()
	cli.Register(doctor.DoctorCommand(
		[]doctor.Check{claudecode.DoctorChecks(os.Getenv, home, exe, hasWrappedStatusline, statuslineEmbedded)},
		[]doctor.Fix{claudecode.RefreshFix(os.Getenv, home)}))
}

// statuslineEmbedded reports statusline.embedded from the user config. An
// unreadable user file counts as not embedded.
func statuslineEmbedded() bool {
	embedded, err := config.StatuslineEmbedded()
	return err == nil && embedded
}

// hasWrappedStatusline reports whether the spindle user config stores a
// wrapped statusline for settings. An unreadable user file counts as stored,
// so doctor does not blame a missing entry it could not read.
func hasWrappedStatusline(settings string) bool {
	_, ok, err := config.WrappedCommand(settings)
	return ok || err != nil
}
