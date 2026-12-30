package graph

import (
	"testing"

	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
)

func TestShellLine(t *testing.T) {
	tests := []struct {
		name  string
		shell []string
		cmd   string
		want  string
	}{
		{"default", []string{"sh", "-c"}, "true", `sh -c 'true'`},
		{"single quote in command", []string{"sh", "-c"}, `echo 'x'`, `sh -c 'echo '\''x'\'''`},
		{"windows", []string{"cmd", "/C"}, "make test", `cmd /C 'make test'`},
		{"word with space", []string{"bash", "-l c"}, "t", `bash '-l c' 't'`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shellLine(tc.shell, tc.cmd); got != tc.want {
				t.Errorf("shellLine = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGateUsesConfiguredShell(t *testing.T) {
	in := finalInput()
	in.Cfg.Commands.Shell = []string{"bash", "-c"}
	in.Run.FixWaves = 1
	in.Run.MinorFindings = nil
	allPass(&in, 26, "final/review", "final/refactor")
	put(&in, rec("final/fix-1", model.StatusDone, 25), rec("final/commit-1", model.StatusDone, 27))
	got := find(t, Decide(in), "gate/unit").Step.Run
	want := "spindle run --step gate/unit -- bash -c 'go test ./...'"
	if got != want {
		t.Errorf("Run = %q, want %q", got, want)
	}
}

func TestStartTierDelegates(t *testing.T) {
	cfg := testCfg()
	cfg.Escalation.Start = map[model.RiskTag]string{model.RiskConcurrency: "strong"}
	task := &plan.Task{Files: []string{"a.go"}, Risk: []model.RiskTag{model.RiskConcurrency}}
	got, want := StartTier(cfg, task), cfg.StartTier(task.Risk, task.Files)
	if got != want || got != 2 {
		t.Errorf("StartTier = %d, cfg.StartTier = %d, want 2", got, want)
	}
}
