package main

import (
	"os"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/doctor"
	"github.com/stanlrt/spindle/internal/harness/claudecode"
)

func init() {
	home, _ := os.UserHomeDir()
	exe, _ := os.Executable()
	cli.Register(doctor.DoctorCommand([]doctor.Check{claudecode.DoctorChecks(os.Getenv, home, exe)}, []doctor.Fix{claudecode.RefreshFix(os.Getenv, home)}))
}
