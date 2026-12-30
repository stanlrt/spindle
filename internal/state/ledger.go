package state

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/gitx"
	"github.com/stanlrt/spindle/internal/model"
)

// Ledger event kinds. RenderLedgerMarkdown lists them in this order.
const (
	KindEscalation = "escalation"
	KindPromotion  = "promotion"
	KindConsultant = "consultant"
	KindMinor      = "minor"
	KindReplan     = "replan"
	// KindReplanKept is the ledger event of a replan that kept the plan.
	KindReplanKept = "replan-kept"
	KindPlanDrift  = "plan-drift"
	KindCommit     = "commit"
	KindNote       = "note"
	KindQuestion   = "question"
	KindAnswer     = "answer"
	KindFriction   = "friction"
	// KindPhase is a chart state change of the run, an item or a parent.
	KindPhase = "phase"
	// KindRuling is an engine ruling, such as a question it answered itself.
	KindRuling = "ruling"
	// KindAccepted is a finding accepted without a fix.
	KindAccepted = "accepted"
)

var ledgerKinds = []string{
	KindEscalation, KindPromotion, KindConsultant, KindMinor,
	KindReplan, KindReplanKept, KindPlanDrift, KindCommit, KindNote,
	KindQuestion, KindAnswer, KindFriction, KindPhase, KindRuling, KindAccepted,
}

const (
	ledgerFile = "ledger.jsonl"
	// ledgerLock serializes keyed appends, so the key check and the write
	// are one step even without the engine lock.
	ledgerLock = "ledger.lock"
)

// LedgerEvent is one line of ledger.jsonl.
type LedgerEvent struct {
	Time time.Time    `json:"time"`
	Kind string       `json:"kind"`
	Step string       `json:"step"`
	Task model.TaskID `json:"task"`
	Text string       `json:"text"`
	// Key identifies an engine effect (<pass>/<n>); a replayed pass gives
	// the same key, and AppendLedger skips it (S17.8).
	Key string `json:"key,omitempty"`
}

// AppendLedger appends ev as one JSON line. A zero Time is set to now (UTC).
// An event with a non-empty Key the ledger already holds is skipped; keyed
// appends hold the ledger lock across the check and the write. A keyed append
// reads and decodes the whole ledger, so a run's keyed lines cost O(n) per
// append and O(n^2) over the run. That cost is accepted: a run writes a few
// hundred lines; a per-run key index would replace the scan if ledgers grew.
func (s *Store) AppendLedger(ev LedgerEvent) error {
	if ev.Key != "" {
		unlock, err := acquireLock(filepath.Join(s.Dir, ledgerLock))
		if err != nil {
			return err
		}
		defer unlock()
		evs, err := s.ReadLedger()
		if err != nil {
			return err
		}
		for _, old := range evs {
			if old.Key == ev.Key {
				return nil
			}
		}
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("state: encode ledger event: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, ledgerFile), os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("state: open ledger: %w", err)
	}
	line := append(b, '\n')
	// A crash can leave a torn last line with no newline; end it first so
	// the new event does not glue onto it.
	if st, serr := f.Stat(); serr == nil && st.Size() > 0 {
		var last [1]byte
		if _, rerr := f.ReadAt(last[:], st.Size()-1); rerr == nil && last[0] != '\n' {
			line = append([]byte{'\n'}, line...)
		}
	}
	_, werr := f.Write(line)
	cerr := f.Close()
	if werr != nil {
		return fmt.Errorf("state: append ledger: %w", werr)
	}
	if cerr != nil {
		return fmt.Errorf("state: close ledger: %w", cerr)
	}
	return nil
}

// ReadLedger returns all events in file order. A run with no ledger yet has
// none. A torn final line is skipped; see ReadLedgerTorn.
func (s *Store) ReadLedger() ([]LedgerEvent, error) {
	evs, _, err := s.ReadLedgerTorn()
	return evs, err
}

// ReadLedgerTorn returns the events and the number of skipped torn lines. A
// crash or a racing append can leave a partial line; AppendLedger ends it
// with a newline before the next event, so it can sit mid-file. Every line that
// does not parse is skipped and counted.
func (s *Store) ReadLedgerTorn() ([]LedgerEvent, int, error) {
	f, err := os.Open(filepath.Join(s.Dir, ledgerFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("state: open ledger: %w", err)
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var evs []LedgerEvent
	torn := 0
	for {
		line, rerr := r.ReadBytes('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, 0, fmt.Errorf("state: read ledger: %w", rerr)
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var ev LedgerEvent
			if err := json.Unmarshal(trimmed, &ev); err != nil {
				torn++
			} else {
				evs = append(evs, ev)
			}
		}
		if errors.Is(rerr, io.EOF) {
			return evs, torn, nil
		}
	}
}

// RenderLedgerMarkdown renders events as one "## <Kind>" section per kind
// present, in ledgerKinds order, then any unknown kinds sorted by name. Each
// line is "- <RFC3339> <task or step>: <text>". Empty input gives "".
func RenderLedgerMarkdown(evs []LedgerEvent) string {
	if len(evs) == 0 {
		return ""
	}
	byKind := map[string][]LedgerEvent{}
	for _, ev := range evs {
		byKind[ev.Kind] = append(byKind[ev.Kind], ev)
	}
	var kinds []string
	for _, k := range ledgerKinds {
		if len(byKind[k]) > 0 {
			kinds = append(kinds, k)
		}
	}
	var unknown []string
	for k := range byKind {
		if !isKnownKind(k) {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	kinds = append(kinds, unknown...)

	var b strings.Builder
	for i, k := range kinds {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "## %s\n\n", k)
		for _, ev := range byKind[k] {
			ts := ev.Time.UTC().Format(time.RFC3339)
			label := string(ev.Task)
			if label == "" {
				label = ev.Step
			}
			if label == "" {
				fmt.Fprintf(&b, "- %s: %s\n", ts, ev.Text)
			} else {
				fmt.Fprintf(&b, "- %s %s: %s\n", ts, label, ev.Text)
			}
		}
	}
	return b.String()
}

func isKnownKind(k string) bool {
	for _, known := range ledgerKinds {
		if k == known {
			return true
		}
	}
	return false
}

// LedgerCommand is `spindle ledger [--md] [--friction] [--run ID]`: the current
// run's ledger, or the given run's, as JSON lines, as markdown, or as the
// friction lines.
func LedgerCommand() cli.Command {
	return cli.Command{
		Name:    "ledger",
		Summary: "print the run ledger as JSON lines, markdown with --md, or friction lines with --friction",
		Run:     ledgerMain,
	}
}

func ledgerMain(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("ledger", flag.ContinueOnError)
	fl.SetOutput(stderr)
	md := fl.Bool("md", false, "render the ledger as markdown")
	runID := fl.String("run", "", "run id (default: the current run)")
	friction := fl.Bool("friction", false, "print only friction events, one per line")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() != 0 {
		fmt.Fprintf(stderr, "spindle: ledger takes no positional arguments\n")
		return 2
	}
	if *friction && *md {
		fmt.Fprintf(stderr, "spindle: --friction and --md do not combine\n")
		return 2
	}
	repo, err := gitx.Open(".")
	if err != nil {
		fmt.Fprintf(stderr, "spindle: %v\n", err)
		return 1
	}
	var s *Store
	if *runID == "" {
		s, err = Active(repo.Root)
		if err != nil {
			fmt.Fprintf(stderr, "spindle: %v\n", err)
			return 1
		}
	} else {
		if !ValidRunID(*runID) {
			fmt.Fprintf(stderr, "spindle: invalid run id %q\n", *runID)
			return 1
		}
		s = Open(repo.Root, *runID)
		if _, err := s.Load(); err != nil {
			fmt.Fprintf(stderr, "spindle: run %s: %v\n", *runID, err)
			return 1
		}
	}
	evs, torn, err := s.ReadLedgerTorn()
	if err != nil {
		fmt.Fprintf(stderr, "spindle: %v\n", err)
		return 1
	}
	if torn > 0 {
		fmt.Fprintf(stderr, "spindle: skipped %d torn ledger line(s)\n", torn)
	}
	if *md {
		fmt.Fprint(stdout, RenderLedgerMarkdown(evs))
		return 0
	}
	if *friction {
		for _, ev := range evs {
			if ev.Kind != KindFriction {
				continue
			}
			ts := ev.Time.UTC().Format(time.RFC3339)
			if ev.Step == "" {
				fmt.Fprintf(stdout, "%s %s\n", ts, ev.Text)
			} else {
				fmt.Fprintf(stdout, "%s %s: %s\n", ts, ev.Step, ev.Text)
			}
		}
		return 0
	}
	for _, ev := range evs {
		b, err := json.Marshal(ev)
		if err != nil {
			fmt.Fprintf(stderr, "spindle: encode ledger event: %v\n", err)
			return 1
		}
		stdout.Write(append(b, '\n'))
	}
	return 0
}
