package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSaveWritesSchema(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"schema": 2`) {
		t.Fatalf("state.json lacks schema 2:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "state.schema1.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a new run wrote a schema-1 backup: %v", err)
	}
}

func TestLoadAbsentSchemaIsCurrent(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rs, err := s.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if rs.Schema != 1 {
		t.Fatalf("Schema = %d, want 1", rs.Schema)
	}
}

func TestLoadRefusesUnknownSchema(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"schema":3,"id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = s.Load()
	var se *SchemaError
	if !errors.As(err, &se) || se.Got != 3 || se.Want != Schema {
		t.Fatalf("err = %v, want SchemaError{Got: 3}", err)
	}
	want := "run 20261214-000000-x was last written by a newer spindle (schema 3); use that version or later"
	if err.Error() != want {
		t.Fatalf("message = %q", err.Error())
	}
	if err := s.Update(func(*RunState) error { return nil }); !errors.As(err, &se) {
		t.Fatalf("Update err = %v, want SchemaError", err)
	}
}

func TestRunOfJobsDir(t *testing.T) {
	root := t.TempDir()
	s := Open(root, "20261214-000000-x")
	gotRoot, id, ok := RunOfJobsDir(s.JobsDir())
	if !ok || id != "20261214-000000-x" || gotRoot != s.Root {
		t.Fatalf("got %q %q %v", gotRoot, id, ok)
	}
	for _, d := range []string{filepath.Join(root, "jobs"), filepath.Join(root, "x", "y", "runs", "bad id", "jobs"),
		filepath.Join(root, ".spindle", "runs", `a\b`, "jobs"), ""} {
		if _, _, ok := RunOfJobsDir(d); ok {
			t.Errorf("%q accepted", d)
		}
	}
}

// schema1State is a schema-1 state.json as an older binary wrote it.
const schema1State = `{
  "schema": 1,
  "id": "20261214-000000-x",
  "plan_path": "docs/plan.md",
  "mode": "plan",
  "label": "x",
  "base_commit": "abc",
  "branch": "main",
  "created": "2026-12-14T00:00:00Z",
  "outcome": "",
  "steps": {
    "task-1/implement": {"id": "task-1/implement", "kind": "agent", "role": "implementer", "task": "1", "state": "done", "status": "done", "statuses": null, "model": "m", "tier": 1, "round": 0, "attempt": 1, "agent_id": "", "base_tree": "t0", "tree": "t1", "scope": ["a.go"], "inputs": null, "started": "2026-12-14T00:00:00Z", "ended": "2026-12-14T00:01:00Z", "deadline": "0001-01-01T00:00:00Z", "report": "r.md", "job_id": ""}
  },
  "items": {"1": {"tier": 1, "failed_at_tier": 0, "rounds": 0, "context_rounds": 0, "committed": false, "commit_sha": "", "last_writer": "", "last_writer_tier": 0, "base_tree": "t0", "replan": ""}},
  "batches": [["1"]],
  "jobs": null,
  "fix_waves": 0,
  "plan_reviews": 1,
  "minor_findings": ["r.md"],
  "start_dirty": null,
  "plan_hash": "h",
  "plan_version": 1,
  "answers": {},
  "version": 7
}
`

func writeSchema1(t *testing.T) (*Store, string) {
	t.Helper()
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, "state.json")
	if err := os.WriteFile(path, []byte(schema1State), 0o644); err != nil {
		t.Fatal(err)
	}
	return s, path
}

func decodeMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode: %v\n%s", err, b)
	}
	return m
}

func TestSchemaUpgradesOne(t *testing.T) {
	s, path := writeSchema1(t)
	rs, err := s.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if rs.Schema != 1 || rs.Chart != nil {
		t.Fatalf("Schema = %d, Chart = %v; want 1 and nil", rs.Schema, rs.Chart)
	}
	if err := s.Update(func(rs *RunState) error { rs.Writer = "v9.9.9"; return nil }); err != nil {
		t.Fatalf("Update: %v", err)
	}
	backup, err := os.ReadFile(filepath.Join(s.Dir, "state.schema1.json"))
	if err != nil || string(backup) != schema1State {
		t.Fatalf("backup = %q, %v; want the schema-1 bytes", backup, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, want := decodeMap(t, after), decodeMap(t, []byte(schema1State))
	if got["schema"] != float64(2) || got["writer"] != "v9.9.9" || got["version"] != float64(8) {
		t.Fatalf("schema, writer, version = %v %v %v", got["schema"], got["writer"], got["version"])
	}
	// Only schema, writer and the Update counter change.
	for _, k := range []string{"schema", "writer", "version"} {
		delete(got, k)
		delete(want, k)
	}
	if !reflect.DeepEqual(got, want) {
		gb, _ := json.MarshalIndent(got, "", " ")
		wb, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("round trip changed fields:\ngot  %s\nwant %s", gb, wb)
	}
	rs, err = s.Load()
	if err != nil || rs.Schema != 2 {
		t.Fatalf("reload: %v, schema %d", err, rs.Schema)
	}
}

func TestSchemaBackupOnce(t *testing.T) {
	s, path := writeSchema1(t)
	if err := s.Update(func(*RunState) error { return nil }); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(s.Dir, "state.schema1.json")
	// A schema-1 file written again (an older binary saved in between) does
	// not replace the first backup.
	if err := os.WriteFile(path, []byte(strings.Replace(schema1State, `"label": "x"`, `"label": "y"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.Update(func(*RunState) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	backup, err := os.ReadFile(backupPath)
	if err != nil || string(backup) != schema1State {
		t.Fatalf("backup = %q, %v; want the first schema-1 bytes", backup, err)
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), TempMark) {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}

func TestSchemaRejectsThree(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"schema":3,"writer":"v2.0.0","id":"20261214-000000-x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = s.Load()
	var se *SchemaError
	if !errors.As(err, &se) || se.Got != 3 || se.Writer != "v2.0.0" {
		t.Fatalf("err = %#v, want SchemaError{Got: 3, Writer: v2.0.0}", err)
	}
	want := "run 20261214-000000-x was last written by spindle v2.0.0 (schema 3); use that version or later"
	if err.Error() != want {
		t.Fatalf("message = %q", err.Error())
	}
	// A refused run is never backed up or rewritten.
	if err := s.Update(func(*RunState) error { return nil }); !errors.As(err, &se) {
		t.Fatalf("Update err = %v, want SchemaError", err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "state.schema1.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("backup written for a refused run: %v", err)
	}
}

func sampleChart() *ChartState {
	t0 := time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC)
	return &ChartState{
		Config:    []string{"liveness.ok", "main.tasks", "plan.idle"},
		Seen:      ChartSeen{Done: map[string]time.Time{"task-1/implement": t0}, ReplanSteps: []string{"replan-1"}},
		Review:    ReviewEpisode{Episode: 2, Round: 1, Interruptions: 1, Interrupted: true},
		GatesHead: "deadbeef",
		Entered:   map[string]time.Time{"main.tasks": t0},
		Pass:      42,
	}
}

func TestChartStateRoundTrip(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	chart := sampleChart()
	if err := s.Update(func(rs *RunState) error { rs.Chart = chart.Clone(); return nil }); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.File())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"gates_head"`, `"replan_steps"`, `"interruptions"`, `"entered"`, `"pass": 42`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("state.json lacks %s:\n%s", key, b)
		}
	}
	rs, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rs.Chart, chart) {
		t.Fatalf("Chart = %+v, want %+v", rs.Chart, chart)
	}
	// An empty chart writes no slice or map keys.
	eb, err := json.Marshal(&ChartState{})
	if err != nil {
		t.Fatal(err)
	}
	if string(eb) != `{"seen":{},"review":{}}` {
		t.Fatalf("empty chart = %s", eb)
	}
}

func TestChartStateClone(t *testing.T) {
	if (*ChartState)(nil).Clone() != nil {
		t.Fatal("nil Clone is not nil")
	}
	empty := (&ChartState{}).Clone()
	if empty.Config != nil || empty.Seen.Done != nil || empty.Seen.ReplanSteps != nil || empty.Entered != nil {
		t.Fatalf("Clone of nil fields = %+v, want nil fields", empty)
	}
	orig := sampleChart()
	c := orig.Clone()
	if !reflect.DeepEqual(c, orig) {
		t.Fatalf("Clone = %+v, want %+v", c, orig)
	}
	c.Config[0] = "changed"
	c.Seen.ReplanSteps[0] = "changed"
	c.Seen.Done["new"] = time.Time{}
	c.Entered["new"] = time.Time{}
	c.Review.Round = 9
	if !reflect.DeepEqual(orig, sampleChart()) {
		t.Fatalf("Clone shares state with the original: %+v", orig)
	}
}

func TestFindingsOutsideChart(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	findings := []Finding{
		{ID: "r.md#1", Severity: "minor", Report: "r.md", Path: "a.go", Summary: "nit", State: FindingOpen},
		{ID: "r.md#2", Severity: "major", Report: "r.md", Path: "b.go", Summary: "bug", State: FindingFixed},
		{ID: "r.md#3", Severity: "minor", Report: "r.md", Path: "c.go", Summary: "ok", State: FindingAccepted},
	}
	waves := []Wave{{N: 1, Inputs: []string{"r.md#2", "gate/test@t1"}, After: []string{"r2.md#1"}}}
	if err := s.Update(func(rs *RunState) error {
		rs.Findings, rs.Waves = findings, waves
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.File())
	if err != nil {
		t.Fatal(err)
	}
	m := decodeMap(t, b)
	if _, ok := m["findings"]; !ok {
		t.Fatalf("findings not top-level:\n%s", b)
	}
	if _, ok := m["waves"]; !ok {
		t.Fatalf("waves not top-level:\n%s", b)
	}
	if _, ok := m["chart"]; ok {
		t.Fatalf("nil chart written:\n%s", b)
	}
	// Dropping the chart (as a recovery would) keeps the findings and waves.
	if err := s.Update(func(rs *RunState) error { rs.Chart = sampleChart(); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(rs *RunState) error { rs.Chart = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	rs, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rs.Findings, findings) || !reflect.DeepEqual(rs.Waves, waves) {
		t.Fatalf("Findings = %+v, Waves = %+v", rs.Findings, rs.Waves)
	}
}

func TestDispatchPath(t *testing.T) {
	s := Open(t.TempDir(), "20261214-000000-x")
	if got, want := s.DispatchPath("task-1.2/implement", 1), filepath.Join(s.Dir, "dispatch", "task-1.2__implement"); got != want {
		t.Fatalf("DispatchPath = %s, want %s", got, want)
	}
	if got, want := s.DispatchPath("task-1.2/implement", 2), filepath.Join(s.Dir, "dispatch", "task-1.2__implement__a2"); got != want {
		t.Fatalf("DispatchPath attempt 2 = %s, want %s", got, want)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "dispatch")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("DispatchPath created something: %v", err)
	}
}

func TestProposedPlanPath(t *testing.T) {
	s := Open(t.TempDir(), "20261214-000000-x")
	if got, want := s.ProposedPlanPath("replan-1", 1), filepath.Join(s.Dir, "steps", "replan-1", "plan.proposed.md"); got != want {
		t.Fatalf("ProposedPlanPath = %s, want %s", got, want)
	}
	if got, want := s.ProposedPlanPath("plan-review/fix", 3), filepath.Join(s.Dir, "steps", "plan-review__fix__a3", "plan.proposed.md"); got != want {
		t.Fatalf("ProposedPlanPath attempt 3 = %s, want %s", got, want)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "steps")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ProposedPlanPath created something: %v", err)
	}
}

func TestLedgerKindsKnown(t *testing.T) {
	for kind, want := range map[string]string{KindPhase: "phase", KindRuling: "ruling", KindAccepted: "accepted"} {
		if kind != want {
			t.Errorf("kind %q, want %q", kind, want)
		}
		if !isKnownKind(kind) {
			t.Errorf("kind %q not in ledgerKinds", kind)
		}
	}
	md := RenderLedgerMarkdown([]LedgerEvent{
		{Kind: KindAccepted, Text: "a"}, {Kind: KindPhase, Text: "p"}, {Kind: KindRuling, Text: "r"}, {Kind: "zzz", Text: "z"},
	})
	pi, ri, ai, zi := strings.Index(md, "## phase"), strings.Index(md, "## ruling"), strings.Index(md, "## accepted"), strings.Index(md, "## zzz")
	if pi < 0 || !(pi < ri && ri < ai && ai < zi) {
		t.Fatalf("section order wrong:\n%s", md)
	}
}

func TestLedgerKeySkipsDuplicate(t *testing.T) {
	s, err := CreateRun(t.TempDir(), &RunState{ID: "20261214-000000-x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range []LedgerEvent{
		{Kind: KindPhase, Text: "first", Key: "3/1"},
		{Kind: KindPhase, Text: "replayed", Key: "3/1"},
		{Kind: KindNote, Text: "unkeyed"},
		{Kind: KindNote, Text: "unkeyed"},
		{Kind: KindPhase, Text: "second", Key: "3/2"},
	} {
		if err := s.AppendLedger(ev); err != nil {
			t.Fatal(err)
		}
	}
	// Concurrent writers replaying the same keys append each key once.
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 1; n <= 4; n++ {
				if err := s.AppendLedger(LedgerEvent{Kind: KindRuling, Key: fmt.Sprintf("4/%d", n)}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	evs, err := s.ReadLedger()
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	keys := map[string]int{}
	for _, ev := range evs {
		if ev.Key == "" || strings.HasPrefix(ev.Key, "3/") {
			texts = append(texts, ev.Text)
		}
		keys[ev.Key]++
	}
	if want := []string{"first", "unkeyed", "unkeyed", "second"}; !reflect.DeepEqual(texts, want) {
		t.Fatalf("texts = %v, want %v", texts, want)
	}
	for n := 1; n <= 4; n++ {
		if k := fmt.Sprintf("4/%d", n); keys[k] != 1 {
			t.Errorf("key %s appended %d times", k, keys[k])
		}
	}
}

func TestRecordChartFieldsOmitEmpty(t *testing.T) {
	for name, v := range map[string]any{
		"step": &StepRecord{ID: "x"},
		"item": &ItemState{},
		"run":  &RunState{ID: "x"},
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{`"dispatched"`, `"actions"`, `"action"`, `"phase"`, `"writer"`, `"chart"`, `"findings"`, `"waves"`} {
			if strings.Contains(string(b), key) {
				t.Errorf("%s: empty %s written: %s", name, key, b)
			}
		}
	}
	d := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	b, err := json.Marshal(&StepRecord{Dispatched: &d, Actions: []string{"wave", "abandon"}, Action: "wave"})
	if err != nil {
		t.Fatal(err)
	}
	var rec StepRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Dispatched == nil || !rec.Dispatched.Equal(d) || !reflect.DeepEqual(rec.Actions, []string{"wave", "abandon"}) || rec.Action != "wave" {
		t.Fatalf("round trip = %+v from %s", rec, b)
	}
	b, err = json.Marshal(&ItemState{Phase: "reviewing"})
	if err != nil || !strings.Contains(string(b), `"phase":"reviewing"`) {
		t.Fatalf("item phase = %s, %v", b, err)
	}
}

// A newer schema whose fields changed type reports the schema, not a parse
// error: Load reads the header before the whole state.
func TestLoadNewerSchemaWithChangedFieldType(t *testing.T) {
	s := Open(t.TempDir(), "r")
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.File(), []byte(`{"id":"r","schema":99,"steps":5}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var se *SchemaError
	if _, err := s.Load(); !errors.As(err, &se) || se.Got != 99 {
		t.Fatalf("Load = %v, want a schema-99 error", err)
	}
}

// createOnce writes a new file and keeps the bytes of an existing one, the
// fallback of the schema-1 backup on a filesystem without hard links.
func TestCreateOnceKeepsFirstBytes(t *testing.T) {
	target := filepath.Join(t.TempDir(), "backup.json")
	if err := createOnce(target, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := createOnce(target, []byte("second")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "first" {
		t.Fatalf("file = %q, want the first bytes", b)
	}
}
