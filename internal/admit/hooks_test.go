package admit

import (
	"context"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/jobs"
)

// admitJob admits j as spindle does, with the limits of the config files.
func admitJob(ctx context.Context, j *jobs.Job) error {
	o := Options{Machine: func(root string) (Machine, error) {
		cfg, _, err := config.Load(root)
		if err != nil {
			return Machine{}, err
		}
		return Machine{MinFreeMB: cfg.Machine.MinFreeMB, MaxCPUPressure: cfg.Machine.MaxCPUPressure, Contain: cfg.Machine.Contain}, nil
	}}
	return o.Admit(ctx, j)
}

func onExit(j *jobs.Job) { OnExit(j) }
