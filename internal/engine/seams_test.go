package engine

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stanlrt/spindle/internal/config"
	"github.com/stanlrt/spindle/internal/model"
	"github.com/stanlrt/spindle/internal/plan"
)

// commitConfig writes, adds and commits spindle.toml.
func (e *env) commitConfig(body string) {
	e.t.Helper()
	e.write("spindle.toml", body)
	e.git("add", "spindle.toml")
	e.git("commit", "-q", "-m", "config")
}

// originHead makes origin/<branch> the remote HEAD.
func originHead(e *env, branch string) {
	e.t.Helper()
	e.git("update-ref", "refs/remotes/origin/"+branch, "HEAD")
	e.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+branch)
}

// branchAfterStart starts the quick plan and returns the branch it ends on.
func (e *env) branchAfterStart() string {
	e.t.Helper()
	if _, err := e.start(e.quickPlan(), true, false); err != nil {
		e.t.Fatal(err)
	}
	return e.git("rev-parse", "--abbrev-ref", "HEAD")
}

func TestSeamsProtectedRemoteHead(t *testing.T) {
	e := newEnv(t)
	e.git("switch", "-q", "-c", "trunk")
	originHead(e, "trunk")
	if got := e.branchAfterStart(); got != "feat/demo" {
		t.Errorf("on trunk: branch %q", got)
	}

	e = newEnv(t)
	originHead(e, "trunk")
	if got := e.branchAfterStart(); got != "main" {
		t.Errorf("on main with origin HEAD trunk: branch %q", got)
	}
}

func TestSeamsInitDefaultBranchNeverUnprotectsMaster(t *testing.T) {
	for _, name := range []string{"master", "develop"} {
		e := newEnv(t)
		e.git("config", "init.defaultBranch", map[string]string{"master": "main", "develop": "develop"}[name])
		e.git("branch", "-m", name)
		if got := e.branchAfterStart(); got != "feat/demo" {
			t.Errorf("on %s: branch %q", name, got)
		}
	}
}

func TestSeamsProtectedConfigList(t *testing.T) {
	e := newEnv(t)
	e.commitConfig("[branch]\nprotected = [\"release\"]\n")
	e.git("switch", "-q", "-c", "release")
	if got := e.branchAfterStart(); got != "feat/demo" {
		t.Errorf("on release: branch %q", got)
	}

	e = newEnv(t)
	e.commitConfig("[branch]\nprotected = [\"release\"]\n")
	if got := e.branchAfterStart(); got != "main" {
		t.Errorf("on main: branch %q", got)
	}
}

func TestSeamsDetachedHeadMoves(t *testing.T) {
	e := newEnv(t)
	e.git("switch", "-q", "--detach")
	if got := e.branchAfterStart(); got != "feat/demo" {
		t.Errorf("detached: branch %q", got)
	}
}

func TestSeamsBranchClashAndInvalidName(t *testing.T) {
	e := newEnv(t)
	e.git("branch", "feat/demo")
	if got := e.branchAfterStart(); got != "feat/demo-2" {
		t.Errorf("clash: branch %q", got)
	}

	e = newEnv(t)
	e.commitConfig("[branch]\nname = \"bad..{slug}\"\n")
	_, err := e.start(e.quickPlan(), true, false)
	if err == nil || !strings.Contains(err.Error(), `branch.name renders an invalid branch name "bad..demo"`) {
		t.Errorf("err %v", err)
	}
}

func TestSeamsBranchAndSubjectTemplates(t *testing.T) {
	e := newEnv(t)
	e.commitConfig("[branch]\nname = \"work/{slug}\"\n\n[commit]\nsubject = \"{title} ({type})\"\n")
	dir := "docs/spindle/2026-12-13-feat-demo/"
	e.write(dir+"spec.md", "# spec\n")
	pl := e.write(dir+"plan.md", planText("feat", "demo",
		tk{"1", "Add a", files("a.txt"), "test = \"true\"\nrisk = []\n"},
		tk{"2", "Add b", files("b.txt"), "test = \"true\"\nrisk = []\n"}))
	if _, err := e.start(pl, false, false); err != nil {
		t.Fatal(err)
	}
	if got := e.git("rev-parse", "--abbrev-ref", "HEAD"); got != "work/demo" {
		t.Errorf("branch %q", got)
	}
	if got := e.git("log", "-1", "--format=%s"); got != "spec and plan for demo (feat)" {
		t.Errorf("subject %q", got)
	}
}

func TestSeamsTypeListAtStart(t *testing.T) {
	e := newEnv(t)
	e.commitConfig("[commit]\ntypes = [\"fix\"]\n")
	_, err := e.start(e.quickPlan(), true, false)
	if err == nil || !strings.Contains(err.Error(), `type "feat" is not in [commit] types (allowed: fix)`) {
		t.Errorf("err %v", err)
	}
}

func TestSeamsSchemaTrait(t *testing.T) {
	e := newEnv(t)
	e.write("spindle.toml", "[classes.migrations]\nglobs = [\"db/**\"]\ntraits = [\"schema\"]\n")
	cfg, _, err := config.Load(e.root)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := plan.Parse("p.md", []byte(planText("feat", "demo", tk{"1", "Add db", files("db/1.sql"), "test = \"true\"\nrisk = []\n"})))
	if err != nil {
		t.Fatal(err)
	}
	derive(pl, cfg)
	if !slices.Contains(pl.Tasks["1"].Risk, model.RiskDataMigration) {
		t.Errorf("risk %v", pl.Tasks["1"].Risk)
	}
}

func TestSeamsWarningsAndSharedHelpers(t *testing.T) {
	e := newEnv(t)
	e.commitConfig("[[models.override]]\npaths = [\"x/**\"]\nimplementer = { model = \"opus\" }\n")
	var buf bytes.Buffer
	o := e.opts()
	o.Warn = &buf
	if _, err := Start(context.Background(), e.root, e.quickPlan(), true, "lbl", false, o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "spindle: warning: ") || !strings.Contains(buf.String(), "models.override is deprecated") {
		t.Errorf("warnings %q", buf.String())
	}

	cfg := config.Defaults()
	got := sharedOf(cfg)
	if len(got) != 1 || got[0].Helper != cfg.Processes.Shared[0].Helper {
		t.Errorf("shared %+v", got)
	}
}
