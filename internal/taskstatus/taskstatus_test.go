package taskstatus

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/mergepolicy"
	"github.com/stanlrt/spindle/internal/task"
	"github.com/stanlrt/spindle/internal/telemetry"
	"github.com/stanlrt/spindle/internal/termwidth"
)

var update = flag.Bool("update", false, "update golden files")

var now = time.Date(2027, 1, 8, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

// open is a task with a spec that changes only its own folder.
func open(id, title string, needs ...string) task.Folder {
	return touching(id, title, "src/"+id+"/**", needs...)
}

func touching(id, title, glob string, needs ...string) task.Folder {
	f := stubOf(id, title, needs...)
	f.TOML = fmt.Appendf(f.TOML, "touches = [%q]\n[[accept]]\nrule = \"r\"\ncheck = \"c\"\ndeliverable = true\n", glob)
	f.HasSpec, f.Spec = true, []byte("# Spec\n\nText.\n")
	return f
}

func stubOf(id, title string, needs ...string) task.Folder {
	var quoted []string
	for _, n := range needs {
		quoted = append(quoted, fmt.Sprintf("%q", n))
	}
	return task.Folder{Dir: "docs/spindle/tasks/" + id,
		TOML: fmt.Appendf(nil, "title = %q\nneeds = [%s]\n", title, strings.Join(quoted, ", "))}
}

func closed(id string) task.ClosedFile {
	blob := strings.Repeat("0123456789", 4)
	return task.ClosedFile{ID: id, Data: []byte(strings.Join([]string{"2027-01-07", id, "done", blob, blob, "Title"}, "\t") + "\n")}
}

func building(id string, started, progress time.Duration) lifecycle.Record {
	return lifecycle.Record{Task: id, State: lifecycle.Building, Slot: true, Harness: "claude-code",
		Attempt: 1, Launched: true, Proven: true, LaunchedAt: ago(started),
		Session:  lifecycle.Session{Harness: "claude-code", ID: "5e55-" + id},
		Lease:    lifecycle.Lease{Length: time.Hour, Renewed: ago(progress), Ends: ago(progress).Add(time.Hour)},
		Branch:   "spindle/" + id,
		Worktree: "/work/app.spindle/" + id,
	}
}

func blocked(id string, by lifecycle.Event, reason string) lifecycle.Record {
	r := building(id, 3*time.Hour, 2*time.Hour)
	r.State, r.Slot, r.BlockedIn, r.BlockedBy, r.Reason = lifecycle.Blocked, false, lifecycle.Building, by, reason
	return r
}

func mergeReady(id, ref string) lifecycle.Record {
	r := building(id, 5*time.Hour, 4*time.Hour)
	r.State, r.Slot = lifecycle.MergeReady, false
	r.Candidate = &lifecycle.Candidate{Commit: "c", Base: "b", Attempt: 1, Ref: ref}
	return r
}

func normalDay() Input {
	starting := lifecycle.Record{Task: "audit-log", State: lifecycle.Starting, Harness: "claude-code"}
	return Input{
		Now: now, Serving: true,
		Graph: task.NewGraph([]task.Folder{
			open("export-csv", "Export a report as CSV", "report-model"),
			open("export-pdf", "Export a report as PDF", "export-csv"),
			open("mail-report", "Send a report by mail every week", "export-csv", "export-pdf"),
			open("import-json", "Import reports from JSON"),
			open("audit-log", "Keep a log of every change"),
			open("dark-mode", "Offer a dark theme"),
			open("search", "Search in all reports"),
			open("login-page", "New login page"),
			touching("json-schema", "Describe the import format", "src/import-json/schema/**"),
			stubOf("mobile-app", "Show reports on a phone"),
			stubOf("share-link", "Share a report with a link", "login-page"),
			touching("old-cleanup", "Remove the old importer", "src/old/**", "no-such-task"),
		}, []task.ClosedFile{closed("report-model")}),
		Records: []lifecycle.Record{
			starting,
			mergeReady("dark-mode", "https://github.com/example/app/pull/41"),
			blocked("export-csv", lifecycle.EventBlock, "the agent asks: Which separator should the file use, a comma or a semicolon?"),
			building("import-json", 130*time.Minute, 4*time.Minute),
			blocked("login-page", lifecycle.EventNeedsInput, "the session waits for you: allow the command npm install"),
		},
		Open: map[string]string{
			"export-csv":  "claude --resume 5e55-export-csv",
			"import-json": "claude attach 5e55-import-json",
			"login-page":  "claude attach 5e55-login-page",
		},
	}
}

func manyTasks() Input {
	in := Input{Now: now, Serving: true}
	var folders []task.Folder
	for i := range 300 {
		id := fmt.Sprintf("task-%03d", i)
		title := fmt.Sprintf("Build part %d", i)
		switch {
		case i < 12:
			in.Records = append(in.Records, blocked(id, lifecycle.EventBlock, "the agent asks: "+strings.Repeat("why is this so and not otherwise? ", 12)))
		case i < 26:
			in.Records = append(in.Records, building(id, time.Duration(i)*time.Hour, time.Minute))
		case i >= 60 && i < 160:
			folders = append(folders, open(id, title, fmt.Sprintf("task-%03d", i-60), fmt.Sprintf("task-%03d", i-50)))
			continue
		case i >= 160 && i < 220:
			folders = append(folders, stubOf(id, title))
			continue
		case i >= 220 && i < 260:
			folders = append(folders, stubOf(id, title, "task-030"))
			continue
		case i >= 260 && i < 270:
			folders = append(folders, open(id, title, "gone"))
			continue
		case i >= 270 && i < 280:
			folders = append(folders, open(id, title, "task-260"))
			continue
		case i >= 280:
			folders = append(folders, touching(id, title, "src/task-020/**"))
			continue
		}
		folders = append(folders, open(id, title))
	}
	in.Graph = task.NewGraph(folders, nil)
	return in
}

func allBlocked() Input {
	return Input{
		Now: now, Serving: true,
		Graph: task.NewGraph([]task.Folder{
			open("a-setup", "Set up the project"), open("b-format", "Choose the format"), open("c-publish", "Publish the site"),
			open("d-start", "Start in an old branch"), open("e-model", "Try another model"), open("f-lost", "Read an old record"),
			open("g-next", "Go on after the format", "b-format"),
		}, nil),
		Records: []lifecycle.Record{
			blocked("a-setup", lifecycle.EventSetupFailed, "the setup command failed: exit code 1\n\x1b[31mnpm error\x1b[0m missing\tpackage"),
			blocked("b-format", lifecycle.EventBlock, "the agent asks: Which format?"),
			blocked("c-publish", lifecycle.EventPublishFail, "the candidate could not be published or taken back: no access; close https://github.com/example/app/pull/7 by hand"),
			blocked("d-start", lifecycle.EventBranchFound, "found the branch spindle/d-start, but no record of the work there; a reply starts a new session in it"),
			{Task: "e-model", State: lifecycle.Starting, Harness: "claude-code",
				Refusal: lifecycle.Refused{Reason: "the profile names the unknown model \"big-2\"; change it in .spindle.toml", At: ago(time.Minute)}},
		},
		Unreadable: []*lifecycle.UnreadableError{{Task: "f-lost", Err: errors.New("its schema is 9, and this spindle knows only 1")}},
		SetAside:   []lifecycle.Copy{{Task: "f-lost", Path: "/work/app/.git/spindle/tasks/f-lost.json.broken"}},
		Faults:     []string{".spindle.toml:3: max_tasks: is not a number; write it like max_tasks = 2"},
	}
}

// afterClosing has tasks that left the graph, and a file with two problems.
func afterClosing() Input {
	broken := open("broken", "Two mistakes", "gone", "lost")
	return Input{
		Now: now, Serving: true,
		Graph: task.NewGraph([]task.Folder{broken, open("behind", "Needs the broken one", "broken"), open("publishing", "Show the work")}, nil),
		Records: []lifecycle.Record{
			{Task: "old-job", State: lifecycle.Done, Kept: "the worktree /work/app.spindle/old-job has changes that are in no commit"},
			{Task: "old-note", State: lifecycle.Done, Corrections: []lifecycle.Message{{Text: "use tabs", At: ago(time.Hour)}}},
			{Task: "tidy", State: lifecycle.Done, Effects: []lifecycle.Effect{{Kind: lifecycle.Cleanup}}},
			{Task: "publishing", State: lifecycle.MergeReady, Effects: []lifecycle.Effect{{Kind: lifecycle.Publish, NotBefore: now.Add(time.Minute)}}},
		},
	}
}

func stoppedHarness() Input {
	const lost = "the session ended without a claim, for the second time"
	const failed = "no session came up: the login has expired"
	return Input{
		Now: now,
		Graph: task.NewGraph([]task.Folder{
			open("search", "Search in all reports"), open("login-page", "New login page"), open("tags", "Tag a report"),
			open("import-json", "Import reports from JSON"), open("dark-mode", "Offer a dark theme"),
			open("audit-log", "Keep a log", "search"), open("codex-job", "Work on the other harness"),
		}, nil),
		Records: []lifecycle.Record{
			blocked("search", lifecycle.EventSessionLost, lost),
			blocked("login-page", lifecycle.EventLaunchFailed, failed),
			building("import-json", 40*time.Minute, 20*time.Second),
			{Task: "tags", State: lifecycle.Starting, Harness: "claude-code"},
			{Task: "codex-job", State: lifecycle.Starting, Harness: "codex"},
		},
		Harnesses: lifecycle.Harnesses{
			"codex": {Refusal: lifecycle.Refused{Reason: "codex is not installed; run: npm install -g codex", At: ago(time.Second)}},
			"claude-code": {StoppedAt: ago(25 * time.Minute), Failures: []lifecycle.Failure{
				{Task: "search", Reason: lost, At: ago(time.Hour)},
				{Task: "login-page", Reason: failed, At: ago(25 * time.Minute)},
			}},
		},
	}
}

func oddTitles() Input {
	long := strings.TrimSuffix(strings.Repeat("a-very-long-name-", 4), "-")[:60]
	return Input{
		Now: now, Serving: true,
		Graph: task.NewGraph([]task.Folder{
			open(long, strings.Repeat("A title that does not end ", 20)),
			open("wide", strings.Repeat("日本語のとても長い題名", 12)),
			open("emoji", "👩‍💻 "+strings.Repeat("🚀", 60)),
			open("marks", strings.Repeat("e\u0301", 110)),
			open("turned", "a title that \u202eturns the text around"),
			open("one-word", strings.Repeat("x", 300)),
			stubOf("Bad Name", "The folder has a wrong name"),
		}, nil),
		Records: []lifecycle.Record{
			blocked(long, lifecycle.EventBlock, "the agent asks: "+strings.Repeat("y", 250)),
			blocked("wide", lifecycle.EventBlock, strings.Repeat("日本語 ", 60)),
			building("one-word", time.Hour, time.Minute),
		},
	}
}

func clockBack() Input {
	in := normalDay()
	in.Now = now.Add(-24 * time.Hour)
	in.Harnesses = lifecycle.Harnesses{"claude-code": {StoppedAt: now, Failures: []lifecycle.Failure{{Task: "search", Reason: "no session came up", Try: true}}}}
	return in
}

var events = []Event{
	{At: ago(4 * time.Hour), Event: lifecycle.EventDispatch},
	{At: ago(4 * time.Hour), Event: lifecycle.EventLaunch},
	{At: ago(238 * time.Minute), Event: lifecycle.EventSessionSeen},
	{At: ago(3 * time.Hour), Event: lifecycle.EventReply, Text: "Keep the old names\nof the columns"},
	{At: ago(2 * time.Hour), Event: lifecycle.EventBlock, Text: "Which separator should the file use, a comma or a semicolon?"},
}

func TestGolden(t *testing.T) {
	detail := func(in Input, id string, events ...Event) string {
		t.Helper()
		got, ok := Detail(in, id, events)
		if !ok {
			t.Fatalf("no task %s", id)
		}
		return got
	}
	corrected := normalDay()
	corrected.Records[2].Corrections = []lifecycle.Message{{Text: "Keep the old names of the columns"}}
	narrow := func(in Input, width int) Input {
		in.Width = width
		return in
	}
	for name, got := range map[string]string{
		"normal-day-60":      Overview(narrow(normalDay(), 60)),
		"normal-day-40":      Overview(narrow(normalDay(), 40)),
		"task-blocked-60":    detail(narrow(corrected, 60), "export-csv", events...),
		"stopped-harness-60": Overview(narrow(stoppedHarness(), 60)),
		"empty":              Overview(Input{Now: now, Serving: true}),
		"empty-no-serve":     Overview(Input{}),
		"normal-day":         Overview(normalDay()),
		"300-tasks":          Overview(manyTasks()),
		"all-blocked":        Overview(allBlocked()),
		"after-closing":      Overview(afterClosing()),
		"only-closed":        Overview(Input{Now: now, Serving: true, Records: afterClosing().Records[:3]}),
		"stopped-harness":    Overview(stoppedHarness()),
		"odd-titles":         Overview(oddTitles()),
		"clock-back":         Overview(clockBack()),
		"task-blocked":       detail(corrected, "export-csv", events...),
		"task-running":       detail(normalDay(), "import-json"),
		"task-merge":         detail(normalDay(), "dark-mode"),
		"task-held":          detail(normalDay(), "json-schema"),
		"task-waiting":       detail(normalDay(), "mail-report"),
		"task-invalid":       detail(normalDay(), "old-cleanup"),
		"task-stub":          detail(normalDay(), "mobile-app"),
		"task-unreadable":    detail(allBlocked(), "f-lost"),
		"task-closed":        detail(afterClosing(), "old-job"),
		"task-stopped":       detail(stoppedHarness(), "tags"),
		"task-clock-back":    detail(clockBack(), "export-csv", events...),
		"task-many-events":   detail(manyTasks(), "task-012", append(events, events...)...),
	} {
		t.Run(name, func(t *testing.T) {
			golden(t, name, got)
			width := mostWidth
			if strings.HasSuffix(name, "-60") {
				width = 60
			} else if strings.HasSuffix(name, "-40") {
				width = 40
			}
			checkLines(t, got, width)
		})
	}
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".txt")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs\n--- got ---\n%s--- want ---\n%s", name, got, want)
	}
}

// uncut matches a command, a path or an address, which may be too long.
var uncut = regexp.MustCompile(`^ *(open it: +|worktree: +|pull request: +)?(spindle|claude|https:|/|the whole text:|the first of) ?`)

// checkLines holds what is true for every text.
func checkLines(t *testing.T, text string, width int) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) > 90 {
		t.Errorf("%d lines are too many to read", len(lines))
	}
	for _, l := range lines {
		if w := termwidth.Width(l); w > width && !uncut.MatchString(l) {
			t.Errorf("%d cells: %s", w, l)
		}
		if strings.TrimRight(l, " ") != l {
			t.Errorf("blanks at the end: %q", l)
		}
		if strings.ContainsFunc(l, func(r rune) bool { return unicode.IsControl(r) || r == 0x202e }) {
			t.Errorf("control character: %q", l)
		}
	}
}

func TestUnknownTask(t *testing.T) {
	if got, ok := Detail(normalDay(), "nothing", nil); ok {
		t.Errorf("got %q", got)
	}
}

// TestExactIsNotCut: a cut command or path is of no use.
func TestExactIsNotCut(t *testing.T) {
	long := strings.Repeat("/folder", 30)
	in := normalDay()
	in.Open["login-page"] = "cd " + long + " && claude"
	in.SetAside = []lifecycle.Copy{{Task: "a", Path: long}}
	for _, want := range []string{"    cd " + long + " && claude\n", "\n  " + long + "\n"} {
		if got := Overview(in); !strings.Contains(got, want) {
			t.Errorf("%q is missing in\n%s", want, got)
		}
	}
}

// typed splits a printed command as a shell does, and reads it as a request.
func typed(t *testing.T, line string) (id string, q lifecycle.Request) {
	t.Helper()
	var words []string
	word, in, quote := "", false, rune(0)
	for _, r := range line + " " {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			quote, in = r, true
		case quote == 0 && r == ' ':
			if in {
				words = append(words, word)
			}
			word, in = "", false
		default:
			word, in = word+string(r), true
		}
	}
	if quote != 0 || len(words) < 4 || words[0] != "spindle" || words[1] != "task" {
		t.Fatalf("%q is no command", line)
	}
	q.Command = lifecycle.Command(words[1] + " " + words[2])
	for _, w := range words[4:] {
		switch w {
		case "--fresh":
			q.Fresh = true
		case "--now":
			q.Now = true
		default:
			q.Text = w
		}
	}
	return words[3], q
}

// commandLines returns the lines that a reader takes for a command.
func commandLines(text string) []string {
	var out []string
	for l := range strings.Lines(text) {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "spindle task ") {
			out = append(out, l)
		}
	}
	return out
}

// TestCommandsAreValid reads each command that the overview prints and gives
// it to the table of commands.
func TestCommandsAreValid(t *testing.T) {
	kept := lifecycle.Record{Task: "a", State: lifecycle.Done, Kept: "the worktree"}
	late := lifecycle.Record{Task: "a", State: lifecycle.Done, Corrections: []lifecycle.Message{{Text: "use tabs"}}}
	const plain, text, cancel = "spindle task reply a", `spindle task reply a "<text>"`, "spindle task cancel a"
	for _, tc := range []struct {
		name string
		r    lifecycle.Record
		want string
	}{
		{"branch", blocked("a", lifecycle.EventBranchFound, "why"), plain},
		{"busy", blocked("a", lifecycle.EventWorktreeBusy, "why"), plain},
		{"setup", blocked("a", lifecycle.EventSetupFailed, "why"), plain},
		{"launch", blocked("a", lifecycle.EventLaunchFailed, "why"), plain},
		{"input", blocked("a", lifecycle.EventNeedsInput, "why"), text},
		{"block", blocked("a", lifecycle.EventBlock, "why"), text},
		{"rejected", blocked("a", lifecycle.EventRejected, "why"), plain},
		{"idle", blocked("a", lifecycle.EventIdle, "why"), plain},
		{"lease", blocked("a", lifecycle.EventLeaseExpired, "why"), plain},
		{"lost", blocked("a", lifecycle.EventSessionLost, "why"), plain},
		{"publish", blocked("a", lifecycle.EventPublishFail, "why"), plain},
		{"kept", kept, cancel},
		{"late", late, cancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Now: now, Records: []lifecycle.Record{tc.r}}
			if !tc.r.State.Final() {
				in.Graph = task.NewGraph([]task.Folder{open("a", "A")}, nil)
			}
			got := commandLines(Overview(in))
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("commands = %q, want %q", got, tc.want)
			}
			id, q := typed(t, got[0])
			if id != "a" {
				t.Errorf("%q is about %q", got[0], id)
			}
			if err := lifecycle.Check(tc.r, q, lifecycle.Situation{}); err != nil {
				t.Error(err)
			}

			in.By = lifecycle.Builder
			if got := commandLines(Overview(in)); len(got) > 0 {
				t.Errorf("a builder may not run %q", got)
			}
		})
	}
}

func TestUnreadableCommand(t *testing.T) {
	u := &lifecycle.UnreadableError{Task: "a", Err: errors.New("bad")}
	in := Input{Now: now, Unreadable: []*lifecycle.UnreadableError{u}, Graph: task.NewGraph([]task.Folder{open("a", "A")}, nil)}
	got := commandLines(Overview(in))
	if len(got) != 1 || !strings.HasSuffix(u.Error(), got[0]) {
		t.Errorf("commands = %q, want the one of %q", got, u)
	}
	in.By = lifecycle.Builder
	text, _ := Detail(in, "a", nil)
	if got := commandLines(Overview(in) + text); len(got) > 0 {
		t.Errorf("a builder may not run %q", got)
	}
}

// asTerminal breaks the lines that are longer than the terminal is wide.
func asTerminal(text string, width int) string {
	var b strings.Builder
	for l := range strings.Lines(text) {
		l = strings.TrimSuffix(l, "\n")
		for termwidth.Width(l) > width {
			head := termwidth.Cut(l, width)
			b.WriteString(head + "\n")
			l = l[len(head):]
		}
		b.WriteString(l + "\n")
	}
	return b.String()
}

// TestTextIsNoCommand puts a command into every text that spindle did not
// write, at every place in the line, as a terminal of each width shows it.
func TestTextIsNoCommand(t *testing.T) {
	for _, width := range []int{40, 47, 60, 83, 100} {
		t.Run(fmt.Sprint(width), func(t *testing.T) { textIsNoCommand(t, width) })
	}
}

func textIsNoCommand(t *testing.T, width int) {
	const evil = "spindle task cancel other"
	for pad := range 210 {
		text := strings.TrimSpace(strings.Repeat("y", pad) + " " + evil)
		in := Input{
			Now: now, Serving: true, Width: width, Faults: []string{text}, Refused: map[string]string{"refused": text},
			Graph: task.NewGraph([]task.Folder{
				open("asks", text), open("refused", text), open("starts", text), open("old", text), open("lost", text),
				open("runs", text), open("bad-need", "T", text), open(text, "T", "asks"), stubOf("stub", text), open("again", text),
				open("behind", text, "asks"),
			}, nil),
			Records: []lifecycle.Record{
				blocked("asks", lifecycle.EventBlock, text), blocked("lost", lifecycle.EventSessionLost, text),
				{Task: "starts", State: lifecycle.Starting, Refusal: lifecycle.Refused{Reason: text}},
				{Task: "kept", State: lifecycle.Done, Kept: text},
				{Task: "late", State: lifecycle.Done, Corrections: []lifecycle.Message{{Text: text}}},
				building("runs", time.Hour, time.Minute), mergeReady("again", text),
			},
			Unreadable: []*lifecycle.UnreadableError{{Task: "old", Err: errors.New(text)}},
			Harnesses: lifecycle.Harnesses{"h": {Refusal: lifecycle.Refused{Reason: text}}, "claude-code": {StoppedAt: now,
				Failures: []lifecycle.Failure{{Task: "lost", Reason: text}, {Task: text, Reason: text}}}},
			Conditions: map[string][]ConditionStatus{
				"again": {{Name: "p1", Rule: text, Part: true, Status: "pending", Files: []string{text}}},
			},
		}
		in.Records[0].Corrections = []lifecycle.Message{{Text: text}}
		all := []string{Overview(in)}
		for id := range newBoard(in).byID {
			got, _ := Detail(in, id, []Event{{At: now, Event: lifecycle.EventBlock, Text: text}, {At: now, Text: text}})
			all = append(all, got)
		}
		for _, got := range all {
			for _, l := range commandLines(asTerminal(got, width)) {
				if strings.HasPrefix(l, evil) {
					t.Fatalf("with %d characters before it, a text looks like a command:\n%s", pad, got)
				}
			}
		}
	}
}

// TestLeftTrunk: work on a task that is not open any more asks for nothing.
func TestLeftTrunk(t *testing.T) {
	for _, r := range []lifecycle.Record{mergeReady("a", "https://example.com/1"), blocked("a", lifecycle.EventBlock, "why"), building("a", time.Hour, 0)} {
		in := Input{Now: now, Serving: true, Records: []lifecycle.Record{r}}
		got := Overview(in)
		if want := "no open tasks\n\nno longer open on the main branch, spindle serve cleans up:\n  a\n"; got != want {
			t.Errorf("%s: got\n%s\nwant\n%s", r.State, got, want)
		}
		got, _ = Detail(in, "a", nil)
		if !strings.Contains(got, "no longer open on the main branch") || !strings.HasSuffix(got, "commands:\n  spindle status a\n") {
			t.Errorf("%s: got\n%s", r.State, got)
		}
	}
}

// TestOpenAgain: the old record of a reopened task offers no cancel, which
// would cancel the open one.
func TestOpenAgain(t *testing.T) {
	in := Input{Now: now, Serving: true, Graph: task.NewGraph([]task.Folder{open("a", "A")}, nil),
		Records: []lifecycle.Record{{Task: "a", State: lifecycle.Done, Kept: "the worktree"}}}
	if got := Overview(in); !strings.Contains(got, "1 open: 1 ready\n") || strings.Contains(got, "cancel") {
		t.Errorf("got\n%s", got)
	}
	if got, _ := Detail(in, "a", nil); !strings.Contains(got, "is open again") || strings.Contains(got, "cancel") {
		t.Errorf("got\n%s", got)
	}
}

func TestRefusedTask(t *testing.T) {
	const why = `the profile "big-2" is unknown; add it to .spindle.toml`
	in := Input{Now: now, Serving: true, Refused: map[string]string{"a": why},
		Graph: task.NewGraph([]task.Folder{open("a", "A"), open("b", "B", "a")}, nil)}
	got := Overview(in)
	for _, want := range []string{"2 open: 1 waiting on you, 1 waiting for others\n", "  a: A (unblocks 1 task)\n", "    > " + why + "\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in\n%s", want, got)
		}
	}
	if got, _ := Detail(in, "a", nil); !strings.Contains(got, "reason:       > "+why) {
		t.Errorf("got\n%s", got)
	}
}

func TestHeldStarts(t *testing.T) {
	for _, tc := range []struct {
		change func(*Input)
		want   string
	}{
		{func(*Input) {}, "starts when a slot is free"},
		{func(in *Input) { in.Serving = false }, "ready, but spindle serve is not running"},
		{func(in *Input) { in.Faults = []string{"x"} }, "ready, but a fault holds back every new task"},
		{func(in *Input) { in.Harnesses = lifecycle.Harnesses{"h": {StoppedAt: now}} }, "ready, but h starts no sessions"},
		{func(in *Input) { in.Harnesses = lifecycle.Harnesses{"h": {Refusal: lifecycle.Refused{Reason: "x"}}} }, "ready, but h starts no sessions"},
	} {
		in := Input{Now: now, Serving: true, Graph: task.NewGraph([]task.Folder{open("a", "A")}, nil)}
		tc.change(&in)
		detail, _ := Detail(in, "a", nil)
		for _, got := range []string{Overview(in), detail} {
			if !strings.Contains(got, tc.want) {
				t.Errorf("%q is missing in\n%s", tc.want, got)
			}
		}
	}
}

// TestNobodyVanishes: each task that waits for the user is named.
func TestNobodyVanishes(t *testing.T) {
	in := Input{Now: now, Serving: true}
	var folders []task.Folder
	for i := range 120 {
		id := fmt.Sprintf("a-longer-name-%d", i)
		folders = append(folders, open(id, "T"))
		in.Records = append(in.Records, blocked(id, lifecycle.EventBlock, "why"))
	}
	in.Graph = task.NewGraph(folders, nil)
	got := Overview(in)
	checkLines(t, got, mostWidth)
	seen := map[string]bool{}
	for _, w := range strings.Fields(got) {
		seen[strings.Trim(w, ",:")] = true
	}
	for _, r := range in.Records {
		if !seen[r.Task] {
			t.Errorf("%s is not named", r.Task)
		}
	}
}

func TestFailuresOnStoppedHarness(t *testing.T) {
	in := Input{Now: now, Serving: true,
		Graph: task.NewGraph([]task.Folder{open("a", "A"), open("b", "B"), open("c", "C"), open("d", "D", "c"), open("e", "E")}, nil),
		Records: []lifecycle.Record{
			blocked("a", lifecycle.EventSessionLost, "lost"), blocked("b", lifecycle.EventBlock, "a question"),
			blocked("c", lifecycle.EventSessionLost, "lost"), building("e", time.Hour, time.Minute),
		},
		Harnesses: lifecycle.Harnesses{"claude-code": {StoppedAt: now, Failures: []lifecycle.Failure{
			{Task: "a", Reason: "lost"}, {Task: "b", Reason: "lost", Try: true}, {Task: "c", Reason: "lost"},
			{Task: "e", Reason: "lost", Try: true}, {Task: "f", Reason: "lost", Try: true},
		}}},
	}
	const want = `    c (unblocks 1 task):
      > lost
      spindle task reply c
    a:
      > lost
      spindle task reply a
    b:
      > lost
      waits for you for another reason, see below
    e:
      > lost
      is trying again
    f:
      > lost
      is no longer open on the main branch
  b: B
    > a question
    spindle task reply b "<text>"
`
	if got := Overview(in); !strings.Contains(got, want) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestWidth(t *testing.T) {
	for given, want := range map[int]int{-1: 100, 0: 100, 1: 40, 40: 40, 60: 60, 100: 100, 300: 100} {
		if got := newPage(given).width; got != want {
			t.Errorf("width %d becomes %d, want %d", given, got, want)
		}
	}
	in := normalDay()
	at := func(w int) string {
		c := in
		c.Width = w
		return Overview(c)
	}
	if at(-1) != at(0) || at(0) != at(100) || at(100) != at(300) {
		t.Error("default and wide widths should match 100")
	}
	if at(1) != at(40) || at(10) != at(40) {
		t.Error("narrow widths should clamp to 40")
	}
	// When every command is suppressed for an unsafe long id, omit the commands header.
	badID := "a very long unsafe folder name with spaces"
	bad := Input{Now: now, Serving: true, Width: 40, By: lifecycle.Builder,
		Graph: task.NewGraph([]task.Folder{stubOf(badID, "Title")}, nil)}
	if got, ok := Detail(bad, badID, nil); !ok || strings.Contains(got, "commands:") {
		t.Errorf("unexpected commands header in\n%s", got)
	}
}

// TestLongIDStaysWhole: a cut id would name no task.
func TestLongIDStaysWhole(t *testing.T) {
	in := oddTitles()
	in.Width = 40
	long := in.Records[0].Task
	if got := Overview(in); !strings.Contains(got, "\n  "+long+"\n    · A title") {
		t.Errorf("got\n%s", got)
	}
	// A long id without a title does not leave an empty bullet line.
	gone := Input{Now: now, Serving: true, Width: 40, Records: []lifecycle.Record{building(long, time.Hour, 0)}}
	if got := Overview(gone); strings.Contains(got, "·") {
		t.Errorf("unexpected bullet in\n%s", got)
	}
	// At width 40, an 18-cell id must not widen the column and push a shorter sibling onto a second line.
	narrow := Input{Now: now, Serving: true, Width: 40, Graph: task.NewGraph([]task.Folder{
		open("refactor-auth-flow", "Refactor login flow"),
		open("search", "Search all reports!"),
	}, nil)}
	got := Overview(narrow)
	if !strings.Contains(got, "\n  refactor-auth-flow\n    · Refactor login flow\n") {
		t.Errorf("expected long id to wrap onto bullet line in\n%s", got)
	}
	if !strings.Contains(got, "\n  search  Search all reports!\n") {
		t.Errorf("expected shorter sibling to stay on one line in\n%s", got)
	}
}

func TestShell(t *testing.T) {
	for _, tc := range []struct {
		id, want string
		ok       bool
	}{
		{"export-csv", "export-csv", true}, {"Bad Name", "'Bad Name'", true}, {"a;b", "'a;b'", true},
		{"it's", `'it'\''s'`, true}, {"--fresh", "'--fresh'", true}, {"a\x07b", "", false}, {"", "", false},
	} {
		if got, ok := shell(tc.id); ok != tc.ok || ok && got != tc.want {
			t.Errorf("shell(%q) = %q, %t", tc.id, got, ok)
		}
	}
	in := oddTitles()
	if got, _ := Detail(in, "Bad Name", nil); !strings.Contains(got, "\n  spindle status 'Bad Name'\n") {
		t.Errorf("got\n%s", got)
	}
}

func TestCutNamesTheWhole(t *testing.T) {
	in := Input{Now: now, Serving: true, Graph: task.NewGraph([]task.Folder{open("a", "A")}, nil),
		Records: []lifecycle.Record{blocked("a", lifecycle.EventBlock, strings.Repeat("word ", 80)+"END")}}
	if got := Overview(in); !strings.Contains(got, "    the whole text: spindle status a\n") {
		t.Errorf("got\n%s", got)
	}
	if got, _ := Detail(in, "a", nil); !strings.Contains(got, "END") {
		t.Errorf("got\n%s", got)
	}
}

// TestRunningWithoutLive: a task with a record, or with one that cannot be
// read, never looks ready, also when the caller forgot it.
func TestRunningWithoutLive(t *testing.T) {
	in := Input{Now: now, Serving: true,
		Graph:      task.NewGraph([]task.Folder{open("a", "A"), open("b", "B"), touching("c", "C", "src/b/**")}, nil),
		Records:    []lifecycle.Record{building("a", time.Hour, time.Minute)},
		Unreadable: []*lifecycle.UnreadableError{{Task: "b"}},
	}
	got := Overview(in)
	for _, want := range []string{"3 open: 1 waiting on you, 1 in progress, 1 held back", "same files as b"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in\n%s", want, got)
		}
	}
}

func TestAge(t *testing.T) {
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{-2 * time.Minute, ""}, {-time.Second, "under a minute"}, {0, "under a minute"}, {59 * time.Minute, "59m"},
		{time.Hour, "1h 0m"}, {25 * time.Hour, "1d 1h"},
	} {
		if got, ok := age(now, ago(tc.d)); got != tc.want || ok != (tc.want != "") {
			t.Errorf("age(%s) = %q, %t", tc.d, got, ok)
		}
	}
	if _, ok := age(now, time.Time{}); ok {
		t.Error("no time has an age")
	}
}

func TestWrap(t *testing.T) {
	for _, tc := range []struct {
		s     string
		limit int
		want  string
	}{
		{"", 0, ""}, {"one two", 0, "one two"}, {"one two three four", 0, "one two|three four"},
		{"one two three four", 1, "one two..."}, {"1234567890 abc", 0, "1234567890|abc"},
		{"123456789012345", 0, "1234567890|12345"}, {"one two three four five six", 2, "one two|three f..."},
	} {
		if got := strings.Join(wrap(tc.s, 10, tc.limit), "|"); got != tc.want {
			t.Errorf("wrap(%q, 10, %d) = %q, want %q", tc.s, tc.limit, got, tc.want)
		}
	}
}

func TestDetailShowsBrokenMainReason(t *testing.T) {
	rec := blocked("a", lifecycle.EventMainBroken, "the main branch fails the same gates: lint fails on trunk")
	in := Input{
		Now:     now,
		Serving: true,
		Graph:   task.NewGraph([]task.Folder{open("a", "Task A")}, nil),
		Records: []lifecycle.Record{rec},
	}
	got, ok := Detail(in, "a", nil)
	if !ok {
		t.Fatal("Detail returned false")
	}
	if !strings.Contains(got, "waits for the main branch") || !strings.Contains(got, "lint fails on trunk") {
		t.Errorf("Detail missing broken-main reason:\n%s", got)
	}
}

func TestPR5AutoLandApprovalAndNotes(t *testing.T) {
	// 1. Task waiting for approval shows types, GateDualNotes, SameVendorNote, PolicyWarnings, and spindle task approve.
	recWait := lifecycle.Record{
		Task:      "pay",
		State:     lifecycle.MergeReady,
		Candidate: &lifecycle.Candidate{Commit: "c1", Base: "b1", ReviewKey: "rk1", GateDualNotes: []string{"gate strict: trunk=passed, candidate=passed"}},
		Review:    &lifecycle.ReviewState{Key: "rk1", Passed: true, SameVendor: true, SameVendorNote: true},
	}
	// 2. Task ALREADY approved and waiting for a landing lane with AutoLand=true must be in "in progress", NOT "waiting on you"!
	recApproved := lifecycle.Record{
		Task:      "approved",
		State:     lifecycle.MergeReady,
		Candidate: &lifecycle.Candidate{Commit: "c2", Base: "b1", ReviewKey: "rk2"},
		Approval:  lifecycle.Approval{ReviewKey: "rk2", By: "user", At: now},
	}
	// 3. Auto-landing task needing no approval waiting for a lane must be in "in progress", NOT "waiting on you"!
	recAuto := lifecycle.Record{
		Task:      "auto",
		State:     lifecycle.MergeReady,
		Candidate: &lifecycle.Candidate{Commit: "c3", Base: "b1", ReviewKey: "rk3"},
	}

	in := Input{
		Now:            now,
		Width:          40,
		Serving:        true,
		AutoLand:       true,
		PolicyWarnings: []string{"login", "migrations"},
		Graph: task.NewGraph([]task.Folder{
			open("pay", "Billing change"),
			open("approved", "Approved change"),
			open("auto", "Routine cleanup"),
		}, nil),
		Records: []lifecycle.Record{recWait, recApproved, recAuto},
		Decisions: map[string]mergepolicy.Decision{
			"pay": {
				Waits:  true,
				Reason: "merge = ask",
				Types:  []mergepolicy.Match{{Type: "payments", Answer: task.Yes}},
			},
			"approved": {
				Waits:  true,
				Reason: "types: login",
				Types:  []mergepolicy.Match{{Type: "login", Files: []string{"auth/a.go"}}},
			},
			"auto": {Waits: false},
		},
	}

	in.Width = 80
	ov := Overview(in)
	for _, want := range []string{
		"1 waiting on you, 2 in progress",
		"spindle task approve pay",
		"payments (reviewer: yes)",
		"gate strict: trunk=passed, candidate=passed",
		"same-vendor fresh session",
		"finished, waiting for a landing lane",
		"login, migrations",
	} {
		if !strings.Contains(ov, want) {
			t.Errorf("Overview(80) missing %q:\n%s", want, ov)
		}
	}
	if strings.Contains(ov, "spindle task approve approved") || strings.Contains(ov, "merge its pull request") {
		t.Errorf("Overview falsely asked user to approve/merge auto-landing or already-approved task:\n%s", ov)
	}

	// Narrow 40-column output stays cleanly wrapped without breaking commands.
	in.Width = 40
	ovNarrow := Overview(in)
	if !strings.Contains(ovNarrow, "spindle task approve pay") {
		t.Errorf("Overview(40) mangled approve command:\n%s", ovNarrow)
	}
	for line := range strings.Lines(ovNarrow) {
		trimmed := strings.TrimRight(line, "\n")
		if termwidth.Width(trimmed) > 40 {
			t.Errorf("Overview(40) line exceeds 40 cols (%d): %q", termwidth.Width(trimmed), trimmed)
		}
	}

	det, ok := Detail(in, "approved", nil)
	if !ok {
		t.Fatal("Detail(approved) returned false")
	}
	if strings.Contains(det, "waits for your approval") || !strings.Contains(det, "approved by user") {
		t.Errorf("Detail(approved) inconsistent:\n%s", det)
	}
}

func TestPR8OverviewTelemetryAndRisingBlockingChecks(t *testing.T) {
	// Empty / nil telemetry leaves Overview completely unchanged.
	base := Input{Now: now, Serving: true, Width: 80}
	if got := Overview(base); strings.Contains(got, "Telemetry") {
		t.Fatalf("empty telemetry should not render Telemetry section:\n%s", got)
	}

	// Build 10 landed slices whose blocking checks rise from 1 to 4 (triggering
	// both the rising indicator and rising_blocking_checks advisory).
	var recs []telemetry.Record
	pass := true
	cov := 1.0
	for i := range 10 {
		bc := 1
		if i >= 5 {
			bc = 4
		}
		recs = append(recs, telemetry.Record{
			Schema:            telemetry.SchemaVersion,
			TaskID:            fmt.Sprintf("task-%02d", i),
			Attempt:           1,
			RecordedAt:        now.Add(-time.Duration(10-i) * time.Hour),
			Profile:           "big",
			Harness:           "fake",
			Vendor:            "vendor-a",
			DiffAdded:         40,
			DiffDeleted:       10,
			WallSeconds:       120,
			ReviewFirstPass:   &pass,
			ReviewCrossVendor: true,
			ReviewCoverage:    &cov,
			ReviewShards:      1,
			ReviewRounds:      1,
			GateRuns:          bc,
			BlockingChecks:    bc,
			Outcome:           telemetry.OutcomeDone,
		})
	}
	sum := telemetry.Aggregate(recs, nil, telemetry.Options{})
	in := Input{Now: now, Serving: true, Width: 80, Telemetry: &sum}
	got := Overview(in)
	for _, want := range []string{
		"Telemetry (10 slices, 10 landed",
		"overall:",
		"rising 1.0->4.0",
		"Groups:",
		"big / fake / vendor-a",
		"Advisories (informational):",
		"median blocking checks per landed task rising",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Overview with telemetry missing %q:\n%s", want, got)
		}
	}

	// Narrow 40-col rendering stays within 40 columns.
	in.Width = 40
	narrow := Overview(in)
	for line := range strings.Lines(narrow) {
		trimmed := strings.TrimRight(line, "\n")
		if termwidth.Width(trimmed) > 40 {
			t.Errorf("Overview(40) telemetry line exceeds 40 cols (%d): %q", termwidth.Width(trimmed), trimmed)
		}
	}
}

func TestPR8OverviewPriorityOrderAndLivePriority(t *testing.T) {
	// M4: Both Task.TrunkRepair and Live.Priority must sort first in the ready
	// list of Overview ahead of tasks that unblock more dependents, and stay
	// unheld beside a running sweep.
	upkeep := task.Folder{
		Dir:     "docs/spindle/tasks/upkeep-lint-1234567",
		TOML:    []byte("title = \"Repair broken gate lint\"\ntouches = [\"**\"]\n[[accept]]\nrule = \"r\"\ngate = \"lint\"\ndeliverable = true\n"),
		HasSpec: true,
		Spec:    []byte("# Upkeep\n\nTrigger: `trunk-broken:lint`\nPriority: `trunk-repair`\n\n## Goal\nFix.\n"),
	}
	g := task.NewGraph([]task.Folder{
		open("blocker", "Unblocks two"),
		open("dep-1", "Dep 1", "blocker"),
		open("dep-2", "Dep 2", "blocker"),
		open("manual-prio", "Manual priority"),
		upkeep,
	}, nil)
	in := Input{
		Now:     now,
		Serving: true,
		Width:   80,
		Graph:   g,
		Live:    task.Live{Priority: []string{"manual-prio"}},
	}
	ov := Overview(in)
	idxManual := strings.Index(ov, "manual-prio")
	idxUpkeep := strings.Index(ov, "upkeep-lint-1234567")
	idxBlocker := strings.Index(ov, "blocker")
	if idxManual < 0 || idxUpkeep < 0 || idxBlocker < 0 {
		t.Fatalf("missing expected tasks in Overview:\n%s", ov)
	}
	if idxUpkeep > idxBlocker || idxManual > idxBlocker {
		t.Errorf("priority tasks should appear before blocker in Overview:\n%s", ov)
	}
}

func TestPR9HumanConditionsOverviewAndDetail(t *testing.T) {
	parentTOML := `title = "Design with parts"
touches = ["parts/p1/**", "parts/p2/**"]

[[accept]]
rule = "P1 looks good"
human = "p1"
files = ["parts/p1/**"]
deliverable = true

[[accept]]
rule = "P2 looks good"
human = "p2"
files = ["parts/p2/**"]
`
	g := task.NewGraph([]task.Folder{
		{Dir: "docs/spindle/tasks/design", TOML: []byte(parentTOML), HasSpec: true, Spec: []byte("# Spec\n")},
		open("dep", "Uses p1", "design/p1"),
	}, nil)
	rec := mergeReady("design", "")
	rec.Accepted = "c1"
	in := Input{
		Now:     now,
		Serving: true,
		Width:   80,
		Graph:   g,
		Records: []lifecycle.Record{rec},
		Conditions: map[string][]ConditionStatus{
			"design": {
				{Name: "p1", Rule: "P1 looks good", Part: true, Status: "landed", Files: []string{"parts/p1/**"}},
				{Name: "p2", Rule: "P2 looks good", Part: true, Status: "pending", Files: []string{"parts/p2/**"}},
			},
		},
	}
	ov := Overview(in)
	if !strings.Contains(ov, "spindle task approve design/p2") {
		t.Errorf("Overview missing approve command for pending part:\n%s", ov)
	}
	if strings.Contains(ov, "spindle task approve design/p1") {
		t.Errorf("Overview should not prompt to approve landed part p1:\n%s", ov)
	}
	det, ok := Detail(in, "design", []Event{{At: ago(time.Minute), Event: lifecycle.EventPartOnMain, Text: "p1"}})
	if !ok {
		t.Fatal("Detail(design) returned false")
	}
	for _, want := range []string{
		"p1 [landed]: P1 looks good",
		"p2 [pending]: P2 looks good",
		"spindle task approve design/p2",
		`spindle task reopen design/<name> "<reason>"`,
		"a part landed on the main branch: p1",
	} {
		if !strings.Contains(det, want) {
			t.Errorf("Detail(design) missing %q:\n%s", want, det)
		}
	}
	checkLines(t, det, 80)

	// Narrow width (40 cols) wraps quoted human condition lines cleanly without overflow.
	inNarrow := in
	inNarrow.Width = 40
	detNarrow, _ := Detail(inNarrow, "design", nil)
	checkLines(t, detNarrow, 40)

	// completeLive propagates LandedParts from Records when Live.Running omits the task.
	recLanded := building("design", time.Hour, time.Minute)
	recLanded.LandedParts = []string{"p1"}
	live := completeLive(Input{Records: []lifecycle.Record{recLanded}})
	if len(live.Running) != 1 || !slices.Equal(live.Running[0].LandedParts, []string{"p1"}) {
		t.Errorf("completeLive did not copy LandedParts: %+v", live.Running)
	}
}

func TestPriorityAndAgedDisplayAndOrder(t *testing.T) {
	makeTask := func(id, title, prio string) task.Folder {
		f := open(id, title)
		if prio != "" {
			f.TOML = fmt.Appendf(nil, "priority = %q\n%s", prio, string(f.TOML))
		}
		return f
	}
	g := task.NewGraph([]task.Folder{
		makeTask("z-urgent", "Hotfix crash", "urgent"),
		makeTask("y-aged", "Old normal task", ""),
		makeTask("m-high", "Important feature", "high"),
		makeTask("a-normal", "Regular task", ""),
	}, nil)
	in := Input{
		Now:     now,
		Serving: true,
		Width:   100,
		Graph:   g,
		Live: task.Live{
			Now: now,
			Meta: map[string]task.TaskMeta{
				"z-urgent": {Author: "alice@example.com", QueuedAt: ago(time.Minute)},
				"y-aged":   {Author: "bob@example.com", QueuedAt: ago(65 * time.Minute)},
				"m-high":   {Author: "alice@example.com", QueuedAt: ago(time.Minute)},
				"a-normal": {Author: "carol@example.com", QueuedAt: ago(time.Minute)},
			},
			Schedule: task.SchedulePolicy{AgingWindow: 30 * time.Minute, FairShare: true},
		},
	}

	ov := Overview(in)
	for _, want := range []string{"[urgent] Hotfix crash", "(aged) Old normal task", "[high] Important feature"} {
		if !strings.Contains(ov, want) {
			t.Errorf("Overview missing %q:\n%s", want, ov)
		}
	}
	// Dispatch order must be preserved in ready list: z-urgent -> y-aged (score 2) -> m-high (score 1) -> a-normal (score 0).
	idxUrg := strings.Index(ov, "z-urgent")
	idxAged := strings.Index(ov, "y-aged")
	idxHigh := strings.Index(ov, "m-high")
	idxNorm := strings.Index(ov, "a-normal")
	if !(idxUrg < idxAged && idxAged < idxHigh && idxHigh < idxNorm) {
		t.Errorf("ready list order wrong (urg=%d aged=%d high=%d norm=%d):\n%s", idxUrg, idxAged, idxHigh, idxNorm, ov)
	}
	checkLines(t, ov, 100)

	detUrg, ok := Detail(in, "z-urgent", nil)
	if !ok || !strings.Contains(detUrg, "priority:     urgent") {
		t.Errorf("Detail(z-urgent) missing priority field:\n%s", detUrg)
	}
	detAged, ok := Detail(in, "y-aged", nil)
	if !ok || !strings.Contains(detAged, "priority:     normal (aged)") {
		t.Errorf("Detail(y-aged) missing aged priority field:\n%s", detAged)
	}
	detNorm, ok := Detail(in, "a-normal", nil)
	if !ok || strings.Contains(detNorm, "priority:") {
		t.Errorf("Detail(a-normal) should omit priority field for normal non-aged task:\n%s", detNorm)
	}
}

func TestBlendedTelemetryColdStartAndWarm(t *testing.T) {
	priors, err := telemetry.LoadEmbeddedPriors()
	if err != nil {
		t.Fatalf("LoadEmbeddedPriors: %v", err)
	}
	cold := telemetry.BlendSummary(telemetry.Aggregate(nil, nil, telemetry.Options{}), priors, "")

	in := Input{
		Now:              now,
		Serving:          true,
		Width:            80,
		BlendedTelemetry: &cold,
	}
	ov := Overview(in)
	for _, want := range []string{"cold-start priors", "priors:", "r1=", "diff=", "prior=100%"} {
		if !strings.Contains(ov, want) {
			t.Errorf("Overview(cold) missing %q:\n%s", want, ov)
		}
	}
	checkLines(t, ov, 80)

	br := Brief(BriefInput{Input: in, Width: 100})
	if !strings.Contains(br, "telemetry: cold-start priors") {
		t.Errorf("Brief(cold) missing cold-start priors line:\n%s", br)
	}
}
