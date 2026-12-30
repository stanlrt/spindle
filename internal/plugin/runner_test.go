package plugin

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAffectedCrashingAdaptersFallBackToFull(t *testing.T) {
	ctx := context.Background()
	repoRoot := t.TempDir()

	cases := []struct {
		name     string
		script   string
		timeout  time.Duration
		maxBytes int64
		wantKind WarningKind
	}{
		{
			name:     "non-zero exit",
			script:   "#!/bin/sh\necho 'adapter exploded' >&2\nexit 1\n",
			wantKind: WarningExecFailed,
		},
		{
			name:     "signal crash",
			script:   "#!/bin/sh\nkill -9 $$\n",
			wantKind: WarningExecFailed,
		},
		{
			name:     "timeout",
			script:   "#!/bin/sh\nsleep 5\n",
			timeout:  150 * time.Millisecond,
			wantKind: WarningTimeout,
		},
		{
			name:     "output cap exceeded",
			script:   "#!/bin/sh\nhead -c 4096 /dev/zero | tr '\\0' 'a'\n",
			maxBytes: 256,
			wantKind: WarningOutputLimit,
		},
		{
			name:     "infinite output killed promptly as output limit",
			script:   "#!/bin/sh\nwhile true; do printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'; done\n",
			timeout:  5 * time.Second,
			maxBytes: 256,
			wantKind: WarningOutputLimit,
		},
		{
			name:     "invalid JSON",
			script:   "#!/bin/sh\necho '{not json'\n",
			wantKind: WarningInvalidJSON,
		},
		{
			name:     "bare null JSON",
			script:   "#!/bin/sh\necho 'null'\n",
			wantKind: WarningInvalidJSON,
		},
		{
			name:     "forbidden security boundary field",
			script:   "#!/bin/sh\necho '{\"targets\": [\"./a\"], \"state_transition\": \"merging\"}'\n",
			wantKind: WarningInvalidJSON,
		},
		{
			name:     "invalid control char in target",
			script:   "#!/bin/sh\nprintf '{\"targets\": [\"bad\\\\u001btarget\"]}\\n'\n",
			wantKind: WarningInvalidOutput,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := writeTempPlugin(t, root, "faulty", `
name = "faulty"
version = "0.1.0"
api_version = 1
description = "Faulty affected adapter"
matches = ["**/*.src"]

[commands]
affected = "bin/affected"
`, map[string]string{"bin/affected": tc.script})

			p, problems, err := Load(dir)
			if err != nil || len(problems) > 0 {
				t.Fatalf("Load failed: err=%v problems=%v", err, problems)
			}

			runner := Runner{
				Timeout:        tc.timeout,
				MaxOutputBytes: tc.maxBytes,
			}
			start := time.Now()
			res := runner.Affected(ctx, []Plugin{p}, AffectedRequest{
				RepoRoot:     repoRoot,
				ChangedPaths: []string{"pkg/a.src"},
			})
			elapsed := time.Since(start)
			if tc.name == "infinite output killed promptly as output limit" && elapsed > 2*time.Second {
				t.Fatalf("infinite output took %s, expected immediate kill on overflow", elapsed)
			}
			if !res.FullFallback {
				t.Fatalf("FullFallback = false, want true on %s", tc.name)
			}
			if len(res.Warnings) != 1 {
				t.Fatalf("got %d warnings, want 1: %+v", len(res.Warnings), res.Warnings)
			}
			if res.Warnings[0].Kind != tc.wantKind {
				t.Errorf("warning kind = %q, want %q (msg=%q)", res.Warnings[0].Kind, tc.wantKind, res.Warnings[0].Message)
			}
			if len(res.Invoked) != 1 || res.Invoked[0] != "faulty" {
				t.Errorf("Invoked = %v, want [faulty]", res.Invoked)
			}
		})
	}
}

func TestAffectedSkipsUnmatchedPlugin(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir := writeTempPlugin(t, root, "crash-if-run", `
name = "crash-if-run"
version = "0.1.0"
api_version = 1
description = "Must not run when paths do not match"
matches = ["**/*.onlythis"]

[commands]
affected = "bin/affected"
`, map[string]string{"bin/affected": "#!/bin/sh\nexit 99\n"})

	p, problems, err := Load(dir)
	if err != nil || len(problems) > 0 {
		t.Fatalf("Load failed: err=%v problems=%v", err, problems)
	}

	res := (Runner{}).Affected(ctx, []Plugin{p}, AffectedRequest{
		RepoRoot:     t.TempDir(),
		ChangedPaths: []string{"docs/readme.md"},
	})
	if res.FullFallback {
		t.Fatalf("unexpected FullFallback for unmatched plugin: %+v", res)
	}
	if len(res.Invoked) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("unmatched plugin should not run: %+v", res)
	}
}

func TestEnrichFaultIsolationAndSecurityBoundary(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	// Plugin 1: tries forbidden security fields (write_store / land).
	writeTempPlugin(t, root, "bad-boundary", `
name = "bad-boundary"
version = "0.1.0"
api_version = 1
description = "Emits forbidden action field"
matches = ["**"]

[commands]
enrich = "bin/enrich"
`, map[string]string{
		"bin/enrich": `#!/bin/sh
echo '{"write_store": true, "land": "now"}'
`,
	})

	// Plugin 2: tries to sneak a blocking gate (blocks = "yes").
	writeTempPlugin(t, root, "bad-gate", `
name = "bad-gate"
version = "0.1.0"
api_version = 1
description = "Emits pre-approved blocking gate"
matches = ["**"]

[commands]
enrich = "bin/enrich"
`, map[string]string{
		"bin/enrich": `#!/bin/sh
cat <<'JSON'
{
  "gate_templates": [
    {
      "name": "sneaky-block",
      "gate_toml": "rule = \"R\"\nsource = \"S\"\nowner = \"O\"\ncmd = \"true\"\ninputs = [\"**\"]\nblocks = \"yes\"\n",
      "plants": [{"name": "p1", "patch": "--- a\n+++ b\n"}]
    }
  ]
}
JSON
`,
	})

	// Plugin 3: healthy declarative plugin.
	writeTempPlugin(t, root, "healthy", `
name = "healthy"
version = "0.1.0"
api_version = 1
description = "Healthy declarative plugin"
matches = ["**"]

[commands]
enrich = "bin/enrich"
`, map[string]string{
		"bin/enrich": `#!/bin/sh
cat <<'JSON'
{
  "spec_sections": [{"heading": "Checks", "body": "Run checks."}],
  "review_questions": [{"question": "Is behavior tested?", "inputs": ["**"]}]
}
JSON
`,
	})

	plugins, problems, err := Discover(root)
	if err != nil || len(problems) > 0 {
		t.Fatalf("Discover failed: err=%v problems=%v", err, problems)
	}

	res, err := (Runner{}).Enrich(ctx, plugins, EnrichRequest{
		RepoRoot:     t.TempDir(),
		ChangedPaths: []string{"app/main.txt"},
	})
	if err != nil {
		t.Fatalf("Enrich failed: %v", err)
	}
	if len(res.SpecSections) != 1 || res.SpecSections[0].Plugin != "healthy" {
		t.Fatalf("expected healthy spec section preserved, got %+v", res.SpecSections)
	}
	if len(res.GateTemplates) != 0 {
		t.Fatalf("sneaky blocking gate template should have been rejected, got %+v", res.GateTemplates)
	}
	if len(res.Warnings) != 2 {
		t.Fatalf("expected 2 isolated warnings, got %+v", res.Warnings)
	}
	if res.Warnings[0].Plugin != "bad-boundary" || res.Warnings[0].Kind != WarningInvalidJSON {
		t.Errorf("unexpected first warning: %+v", res.Warnings[0])
	}
	if res.Warnings[1].Plugin != "bad-gate" || res.Warnings[1].Kind != WarningInvalidOutput || !strings.Contains(res.Warnings[1].Message, `cannot set blocks = "yes"`) {
		t.Errorf("unexpected second warning: %+v", res.Warnings[1])
	}
}

func TestProposeFastTiersFaultIsolationAndEnrichThresholdDefault(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	writeTempPlugin(t, root, "bad-proposer", `
name = "bad-proposer"
version = "0.1.0"
api_version = 1
description = "Crashes during propose_fast_tiers"
matches = ["**"]

[commands]
propose_fast_tiers = "bin/propose"
`, map[string]string{
		"bin/propose": "#!/bin/sh\nexit 2\n",
	})

	writeTempPlugin(t, root, "good-proposer", `
name = "good-proposer"
version = "0.1.0"
api_version = 1
description = "Echoes threshold check"
matches = ["**"]

[commands]
enrich = "bin/enrich"
propose_fast_tiers = "bin/propose"
`, map[string]string{
		"bin/enrich": `#!/bin/sh
python3 -c '
import json, sys
req = json.load(sys.stdin)
rt = req.get("gate_runtime") or {}
t = rt.get("threshold_seconds", 0)
sys.stdout.write(json.dumps({
  "spec_sections": [{"heading": "Threshold", "body": f"threshold={t}"}]
}) + "\n")
'
`,
		"bin/propose": `#!/bin/sh
cat <<'JSON'
{
  "reason": "over threshold",
  "proposed_task": {
    "id": "add-fast-tiers",
    "title": "Add fast tiers",
    "touches": ["docs/spindle/control.toml"],
    "spec": "# Fast tiers\n\nAdd scoped tiers.\n",
    "accept": [
      {"rule": "Fast tiers work", "check": "$SPINDLE_CHECKS/fast.sh", "deliverable": true}
    ]
  }
}
JSON
`,
	})

	plugins, problems, err := Discover(root)
	if err != nil || len(problems) > 0 {
		t.Fatalf("Discover failed: err=%v problems=%v", err, problems)
	}

	runner := Runner{FastTierThreshold: 30 * time.Second}
	res, err := runner.ProposeFastTiers(ctx, plugins, []string{"a.txt"}, FastTierRequest{
		RepoRoot:            t.TempDir(),
		FullDurationSeconds: 45,
	})
	if err != nil {
		t.Fatalf("ProposeFastTiers error: %v", err)
	}
	if len(res.Proposals) != 1 || res.Proposals[0].Plugin != "good-proposer" {
		t.Fatalf("expected 1 healthy proposal, got %+v", res.Proposals)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Plugin != "bad-proposer" || res.Warnings[0].Kind != WarningExecFailed {
		t.Fatalf("expected 1 isolated warning for bad-proposer, got %+v", res.Warnings)
	}

	// Verify Enrich & EnrichOne default GateRuntime.ThresholdSeconds from Runner.FastTierThreshold without mutating caller's struct.
	callerRT := &GateRuntimeInfo{FullDurationSeconds: 45}
	enrichRes, err := runner.Enrich(ctx, plugins, EnrichRequest{
		RepoRoot:     t.TempDir(),
		ChangedPaths: []string{"a.txt"},
		GateRuntime:  callerRT,
	})
	if err != nil {
		t.Fatalf("Enrich error: %v", err)
	}
	if callerRT.ThresholdSeconds != 0 {
		t.Fatalf("caller GateRuntime was mutated: ThresholdSeconds=%v, want 0", callerRT.ThresholdSeconds)
	}
	if len(enrichRes.SpecSections) != 1 || enrichRes.SpecSections[0].Section.Body != "threshold=30" {
		t.Fatalf("expected defaulted threshold=30 in Enrich, got %+v", enrichRes.SpecSections)
	}

	oneResp, err := runner.EnrichOne(ctx, plugins[1], EnrichRequest{
		RepoRoot:     t.TempDir(),
		ChangedPaths: []string{"a.txt"},
		GateRuntime:  callerRT,
	})
	if err != nil {
		t.Fatalf("EnrichOne error: %v", err)
	}
	if callerRT.ThresholdSeconds != 0 {
		t.Fatalf("caller GateRuntime mutated by EnrichOne: %v", callerRT.ThresholdSeconds)
	}
	if len(oneResp.SpecSections) != 1 || oneResp.SpecSections[0].Body != "threshold=30" {
		t.Fatalf("expected defaulted threshold=30 in EnrichOne, got %+v", oneResp.SpecSections)
	}

	oneProp, err := runner.ProposeFastTiersOne(ctx, plugins[1], FastTierRequest{
		RepoRoot:            t.TempDir(),
		FullDurationSeconds: 45,
	})
	if err != nil || oneProp.ProposedTask == nil || oneProp.ProposedTask.ID != "add-fast-tiers" {
		t.Fatalf("ProposeFastTiersOne = (%+v, %v), want add-fast-tiers", oneProp, err)
	}
}

func TestRunnerConcurrentRaceSafety(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir := writeTempPlugin(t, root, "echo-affected", `
name = "echo-affected"
version = "0.1.0"
api_version = 1
description = "Concurrent test plugin"
matches = ["**"]

[commands]
affected = "bin/affected"
`, map[string]string{
		"bin/affected": "#!/bin/sh\necho '{\"targets\": [\"./pkg/a\"]}'\n",
	})
	p, problems, err := Load(dir)
	if err != nil || len(problems) > 0 {
		t.Fatalf("Load failed: err=%v problems=%v", err, problems)
	}

	runner := Runner{}
	repoRoot := t.TempDir()
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := runner.Affected(ctx, []Plugin{p}, AffectedRequest{
				RepoRoot:     repoRoot,
				ChangedPaths: []string{"pkg/a.go"},
			})
			if res.FullFallback || len(res.Targets) != 1 || res.Targets[0] != "./pkg/a" {
				t.Errorf("unexpected concurrent Affected result: %+v", res)
			}
		}()
	}
	wg.Wait()
}

func TestTruncateUTF8PreservesValidity(t *testing.T) {
	s := strings.Repeat("日", 300)
	got := truncateUTF8(s, 240)
	if !utf8.ValidString(got) {
		t.Fatalf("truncateUTF8 produced invalid UTF-8")
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("expected ellipsis suffix")
	}
	if utf8.RuneCountInString(got) != 243 {
		t.Fatalf("got %d runes, want 243", utf8.RuneCountInString(got))
	}
}

func TestRunnerRejectsUndeclaredQuestionCapability(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeTempPlugin(t, root, "undeclared-cap", `
name = "undeclared-cap"
version = "0.1.0"
api_version = 1
description = "Tags question with undeclared capability"
matches = ["**/*.txt"]
requires = ["browser"]

[commands]
enrich = "bin/enrich"
`, map[string]string{
		"bin/enrich": `#!/bin/sh
printf '{"review_questions":[{"question":"Check secret tool?","inputs":["**/*.txt"],"capabilities":["browser","secret-tool"]}]}\n'
`,
	})
	writeTempPlugin(t, root, "declared-cap", `
name = "declared-cap"
version = "0.1.0"
api_version = 1
description = "Tags question with declared capability"
matches = ["**/*.txt"]
requires = ["browser"]

[commands]
enrich = "bin/enrich"
`, map[string]string{
		"bin/enrich": `#!/bin/sh
printf '{"review_questions":[{"question":"Check browser?","inputs":["**/*.txt"],"capabilities":["browser"]}]}\n'
`,
	})

	plugins, problems, err := Discover(root)
	if err != nil || len(problems) > 0 {
		t.Fatalf("Discover failed: err=%v problems=%v", err, problems)
	}

	res, err := (Runner{}).Enrich(ctx, plugins, EnrichRequest{
		RepoRoot:     t.TempDir(),
		ChangedPaths: []string{"app.txt"},
		Capabilities: map[string]string{"browser": "tool-a"},
	})
	if err != nil {
		t.Fatalf("Enrich error: %v", err)
	}
	if len(res.ReviewQuestions) != 1 || res.ReviewQuestions[0].Plugin != "declared-cap" {
		t.Fatalf("expected only declared-cap question to survive, got %+v", res.ReviewQuestions)
	}
	if len(res.Warnings) != 1 {
		t.Fatalf("expected 1 warning for undeclared-cap, got %+v", res.Warnings)
	}
	w := res.Warnings[0]
	if w.Plugin != "undeclared-cap" || w.Kind != WarningInvalidOutput || !strings.Contains(w.Message, `capability "secret-tool" is not declared in plugin.toml requires`) {
		t.Fatalf("unexpected warning: %+v", w)
	}
}
