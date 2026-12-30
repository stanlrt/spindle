package main

import (
	"github.com/stanlrt/spindle/internal/admit"
	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/engine"
	"github.com/stanlrt/spindle/internal/harness"
	"github.com/stanlrt/spindle/internal/jobs"
	"github.com/stanlrt/spindle/internal/status"
)

// jobOptions connects the job layer to the packages it does not know. The
// jobs commands read it when they run.
var jobOptions = newJobOptions()

func newJobOptions() jobs.Options {
	o := engine.JobOptions()
	o.OwnerEnv = harness.OwnerEnv()
	o.Admit = engine.AdmitOptions().Admit
	o.OnExit = admit.OnExit
	o.IdleAfter = status.IdleAfter
	o.OnIdle = status.OnIdle
	o.UserMinFreeDiskMB = config.UserMinFreeDiskMB
	return o
}
