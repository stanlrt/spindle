package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/stanlrt/spindle/internal/cli"
	"github.com/stanlrt/spindle/internal/dispatch"
	"github.com/stanlrt/spindle/internal/gate"
	"github.com/stanlrt/spindle/internal/lifecycle"
	"github.com/stanlrt/spindle/internal/rounds"
)

func init() {
	cli.Register(cli.Command{
		Name:    "gate",
		Summary: "run, add, prove, approve, or withdraw repository gates",
		Run:     runGate,
	})
}

func gateUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: spindle gate <subcommand> [args]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "subcommands:")
	fmt.Fprintln(w, "  run [--tier edited|affected|full] [--all]   run gates for the requested tier (default: edited)")
	fmt.Fprintln(w, "  evidence --capability <cap> --url <url> --console-errors <n> --network-errors <n> [--screenshot <path>...] [--note <text>]")
	fmt.Fprintln(w, "                                              record a tree-SHA verification evidence receipt")
	fmt.Fprintln(w, "  add <dir>                                   validate, prove, and add a proposed gate to trunk")
	fmt.Fprintln(w, "  prove <name>                                prove a gate against its plants on trunk")
	fmt.Fprintln(w, "  approve <name>                              re-prove and promote a proposed gate to blocking")
	fmt.Fprintln(w, "  withdraw <name> \"<reason>\"                  withdraw a gate on trunk (blocks = \"no\")")
}

func runGate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		gateUsage(stdout)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "run":
		return runGateRun(ctx, rest, stdout, stderr)
	case "evidence":
		return runGateEvidence(ctx, rest, stdout, stderr)
	case "add":
		return runGateAdd(ctx, rest, stdout, stderr)
	case "prove":
		return runGateProve(ctx, rest, stdout, stderr)
	case "approve":
		return runGateApprove(ctx, rest, stdout, stderr)
	case "withdraw":
		return runGateWithdraw(ctx, rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "spindle gate: unknown subcommand %q\n", sub)
		gateUsage(stderr)
		return 2
	}
}

func openDispatchRepo(ctx context.Context) (*dispatch.Repo, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return dispatch.Open(ctx, cwd, dispatch.Options{GateRunner: gate.Shell{}})
}

func runGateRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var (
		tierArg string
		tierSet bool
		allFlag bool
	)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Fprintln(stdout, "usage: spindle gate run [--tier edited|affected|full] [--all]")
			return 0
		case arg == "--all":
			allFlag = true
		case arg == "--tier":
			if i+1 >= len(args) {
				fmt.Fprintln(stderr, "spindle gate run: --tier requires a value (edited, affected, or full)")
				return 2
			}
			i++
			tierArg = args[i]
			tierSet = true
		case strings.HasPrefix(arg, "--tier="):
			tierArg = strings.TrimPrefix(arg, "--tier=")
			tierSet = true
		default:
			fmt.Fprintf(stderr, "spindle gate run: unexpected argument %q\n", arg)
			fmt.Fprintln(stderr, "usage: spindle gate run [--tier edited|affected|full] [--all]")
			return 2
		}
	}
	if tierSet && strings.TrimSpace(tierArg) == "" {
		fmt.Fprintln(stderr, "refused: --tier cannot be empty\nvalid now:\n  spindle gate run --tier edited\n  spindle gate run --tier affected\n  spindle gate run --tier full")
		return 2
	}
	// Validate --tier before checking conflict with --all so valid now never
	// suggests an invalid tier.
	tier := gate.TierEdited
	if tierSet {
		var err error
		tier, err = gate.ParseTier(tierArg)
		if err != nil {
			fmt.Fprintf(stderr, "refused: %v\nvalid now:\n  spindle gate run --tier edited\n  spindle gate run --tier affected\n  spindle gate run --tier full\n", err)
			return 2
		}
	}
	if allFlag && tierSet && tier != gate.TierFull {
		fmt.Fprintf(stderr, "refused: --all conflicts with --tier %s\nvalid now:\n  spindle gate run --tier full\n  spindle gate run --tier %s\n", tier, tier)
		return 2
	}
	if allFlag {
		tier = gate.TierFull
	}

	r, err := openDispatchRepo(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "spindle gate run: %v\n", err)
		return 1
	}
	rep, swing, mergeHints, err := r.GateRun(ctx, tier)
	if err != nil {
		fmt.Fprintf(stderr, "spindle gate run: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "tier: %s (%s)\n", rep.Tier, rep.Took.Round(1e6))
	if rep.Fallback != "" {
		fmt.Fprintf(stdout, "note: %s\n", rep.Fallback)
	}
	for _, hint := range mergeHints {
		fmt.Fprintf(stdout, "note: %s\n", hint)
	}
	if rep.Delegated {
		status := "PASS"
		if rep.CommandRes.Outcome != gate.Passed {
			status = strings.ToUpper(string(rep.CommandRes.Outcome))
		}
		fmt.Fprintf(stdout, "  [%s] %s (%s)\n", status, rep.Command, rep.CommandRes.Took.Round(1e6))
		if rep.CommandRes.Outcome != gate.Passed {
			fmt.Fprintf(stdout, "    %s\n", rep.CommandRes.Why)
		}
	}
	for _, gr := range rep.Results {
		label := "PASS"
		if gr.Result.Outcome != gate.Passed {
			if gr.Gate.Blocks == gate.Proposed {
				label = "PROPOSED " + strings.ToUpper(string(gr.Result.Outcome))
			} else {
				label = strings.ToUpper(string(gr.Result.Outcome))
			}
		}
		fmt.Fprintf(stdout, "  [%s] %s (%s)\n", label, gr.Gate.Name, gr.Result.Took.Round(1e6))
		if gr.Result.Outcome != gate.Passed {
			fmt.Fprintf(stdout, "    %s\n", gr.Result.Why)
		}
	}
	if !rep.Delegated && len(rep.Results) == 0 && len(mergeHints) == 0 {
		fmt.Fprintln(stdout, "  no matching gates")
	}
	if len(swing) > 0 {
		printSwingHint(stderr, swing)
	}
	if !rep.BlockingPassed() {
		return 1
	}
	return 0
}

func printSwingHint(w io.Writer, swing []rounds.Failures) {
	var names []string
	for _, f := range swing {
		if f.Clashes {
			names = append(names, f.Rule.String())
		}
	}
	fmt.Fprintf(w, "\nswing detected between contradicting rules (%s).\n", strings.Join(names, ", "))
	fmt.Fprintln(w, "If two rules cannot both hold, stop and ask a person:")
	fmt.Fprintln(w, `  spindle task block "rules contradict each other"`)
}

func runGateAdd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, "usage: spindle gate add <dir>")
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: spindle gate add <dir>")
		return 2
	}
	r, err := openDispatchRepo(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "spindle gate add: %v\n", err)
		return 1
	}
	res, err := r.GateAdd(ctx, args[0])
	if err != nil {
		return writeGateErr(stderr, "spindle gate add", err, "spindle gate add <dir>")
	}
	fmt.Fprintf(stdout, "added proposed gate %s (commit %.12s, proof %.12s, took %s)\n",
		res.Gate.Name, res.Commit, res.Proof.Key, res.Proof.Took.Round(1e6))
	fmt.Fprintf(stdout, "approve when ready:\n  spindle gate approve %s\n", res.Gate.Name)
	return 0
}

func runGateProve(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, "usage: spindle gate prove <name>")
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: spindle gate prove <name>")
		return 2
	}
	r, err := openDispatchRepo(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "spindle gate prove: %v\n", err)
		return 1
	}
	proof, err := r.GateProve(ctx, args[0])
	if err != nil {
		return writeGateErr(stderr, "spindle gate prove", err, "spindle gate run")
	}
	if !proof.Proven() {
		fmt.Fprintf(stderr, "gate %s is not proven:\n", args[0])
		for _, f := range proof.Faults {
			fmt.Fprintf(stderr, "  fault: %s\n", f)
		}
		for _, u := range proof.Unknown {
			fmt.Fprintf(stderr, "  unknown: %s\n", u)
		}
		return 1
	}
	fmt.Fprintf(stdout, "proven gate %s (key %.12s, took %s)\n", args[0], proof.Key, proof.Took.Round(1e6))
	return 0
}

func runGateApprove(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, "usage: spindle gate approve <name>")
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: spindle gate approve <name>")
		return 2
	}
	r, err := openDispatchRepo(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "spindle gate approve: %v\n", err)
		return 1
	}
	res, err := r.GateApprove(ctx, args[0])
	if err != nil {
		return writeGateErr(stderr, "spindle gate approve", err, "spindle gate prove "+args[0])
	}
	for _, c := range res.Compared {
		fmt.Fprintf(stdout, "  overlap %s: %s (%s)\n", c.With, c.Verdict, c.Reason)
	}
	fmt.Fprintf(stdout, "approved gate %s as blocking (commit %.12s, proof %.12s)\n",
		res.Gate.Name, res.Commit, res.Proof.Key)
	return 0
}

func runGateWithdraw(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, `usage: spindle gate withdraw <name> "<reason>"`)
		return 0
	}
	if len(args) != 2 {
		fmt.Fprintln(stderr, `usage: spindle gate withdraw <name> "<reason>"`)
		return 2
	}
	r, err := openDispatchRepo(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "spindle gate withdraw: %v\n", err)
		return 1
	}
	commit, err := r.GateWithdraw(ctx, args[0], args[1])
	if err != nil {
		return writeGateErr(stderr, "spindle gate withdraw", err, "spindle gate run")
	}
	fmt.Fprintf(stdout, "withdrew gate %s (commit %.12s)\n", args[0], commit)
	return 0
}

func writeGateErr(stderr io.Writer, cmd string, err error, validCmd string) int {
	var (
		refusal         *lifecycle.Refusal
		approvalRefusal *gate.ApprovalRefusal
		invalidErr      *gate.InvalidError
		evidenceRefusal *gate.EvidenceRefusal
	)
	switch {
	case errors.As(err, &refusal):
		fmt.Fprintln(stderr, refusal.Error())
		return 2
	case errors.As(err, &approvalRefusal):
		fmt.Fprintln(stderr, approvalRefusal.Error())
		return 2
	case errors.As(err, &invalidErr):
		fmt.Fprintf(stderr, "refused: %s\nvalid now:\n  %s\n", invalidErr.Error(), validCmd)
		return 2
	case errors.As(err, &evidenceRefusal):
		fmt.Fprintf(stderr, "refused: %s\nvalid now:\n  %s\n", evidenceRefusal.Error(), validCmd)
		return 2
	default:
		fmt.Fprintf(stderr, "%s: %v\n", cmd, err)
		return 1
	}
}

const gateEvidenceUsage = "usage: spindle gate evidence --capability <cap> --url <url> --console-errors <n> --network-errors <n> [--screenshot <path>...] [--note <text>]"

func runGateEvidence(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var (
		req            gate.EvidenceRequest
		hasConsoleErrs bool
		hasNetworkErrs bool
	)
	parseIntArg := func(flagName, raw string) (int, bool) {
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || v < 0 {
			fmt.Fprintf(stderr, "spindle gate evidence: %s must be a non-negative integer (got %q)\n%s\n", flagName, raw, gateEvidenceUsage)
			return 0, false
		}
		return v, true
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		takeValue := func(flagName string) (string, bool) {
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "spindle gate evidence: %s requires a value\n%s\n", flagName, gateEvidenceUsage)
				return "", false
			}
			i++
			return args[i], true
		}
		switch {
		case arg == "-h" || arg == "--help":
			fmt.Fprintln(stdout, gateEvidenceUsage)
			return 0
		case arg == "--capability":
			v, ok := takeValue("--capability")
			if !ok {
				return 2
			}
			req.Capability = v
		case strings.HasPrefix(arg, "--capability="):
			req.Capability = strings.TrimPrefix(arg, "--capability=")
		case arg == "--url":
			v, ok := takeValue("--url")
			if !ok {
				return 2
			}
			req.URL = v
		case strings.HasPrefix(arg, "--url="):
			req.URL = strings.TrimPrefix(arg, "--url=")
		case arg == "--console-errors":
			raw, ok := takeValue("--console-errors")
			if !ok {
				return 2
			}
			v, ok := parseIntArg("--console-errors", raw)
			if !ok {
				return 2
			}
			req.ConsoleErrors = v
			hasConsoleErrs = true
		case strings.HasPrefix(arg, "--console-errors="):
			v, ok := parseIntArg("--console-errors", strings.TrimPrefix(arg, "--console-errors="))
			if !ok {
				return 2
			}
			req.ConsoleErrors = v
			hasConsoleErrs = true
		case arg == "--network-errors":
			raw, ok := takeValue("--network-errors")
			if !ok {
				return 2
			}
			v, ok := parseIntArg("--network-errors", raw)
			if !ok {
				return 2
			}
			req.NetworkErrors = v
			hasNetworkErrs = true
		case strings.HasPrefix(arg, "--network-errors="):
			v, ok := parseIntArg("--network-errors", strings.TrimPrefix(arg, "--network-errors="))
			if !ok {
				return 2
			}
			req.NetworkErrors = v
			hasNetworkErrs = true
		case arg == "--screenshot":
			v, ok := takeValue("--screenshot")
			if !ok {
				return 2
			}
			req.Screenshots = append(req.Screenshots, v)
		case strings.HasPrefix(arg, "--screenshot="):
			req.Screenshots = append(req.Screenshots, strings.TrimPrefix(arg, "--screenshot="))
		case arg == "--note":
			v, ok := takeValue("--note")
			if !ok {
				return 2
			}
			req.Note = v
		case strings.HasPrefix(arg, "--note="):
			req.Note = strings.TrimPrefix(arg, "--note=")
		default:
			fmt.Fprintf(stderr, "spindle gate evidence: unexpected argument %q\n%s\n", arg, gateEvidenceUsage)
			return 2
		}
	}
	if strings.TrimSpace(req.Capability) == "" {
		fmt.Fprintf(stderr, "spindle gate evidence: --capability is required\n%s\n", gateEvidenceUsage)
		return 2
	}
	if strings.TrimSpace(req.URL) == "" {
		fmt.Fprintf(stderr, "spindle gate evidence: --url is required\n%s\n", gateEvidenceUsage)
		return 2
	}
	if !hasConsoleErrs {
		fmt.Fprintf(stderr, "spindle gate evidence: --console-errors is required\n%s\n", gateEvidenceUsage)
		return 2
	}
	if !hasNetworkErrs {
		fmt.Fprintf(stderr, "spindle gate evidence: --network-errors is required\n%s\n", gateEvidenceUsage)
		return 2
	}

	r, err := openDispatchRepo(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "spindle gate evidence: %v\n", err)
		return 1
	}
	rec, err := r.GateEvidence(ctx, req)
	if err != nil {
		return writeGateErr(stderr, "spindle gate evidence", err, "spindle gate evidence --capability browser --url <url> --console-errors 0 --network-errors 0 --screenshot <path>")
	}
	fmt.Fprintf(stdout, "recorded %s evidence for tree %.12s (commit %.12s, url=%s, console_errors=%d, network_errors=%d, screenshots=%d)\n",
		rec.Capability, rec.TreeSHA, rec.Commit, rec.URL, rec.ConsoleErrors, rec.NetworkErrors, len(rec.Screenshots))
	if probs := rec.VerificationProblems(); len(probs) > 0 {
		fmt.Fprintf(stderr, "spindle gate evidence: verification failed: %s\n", strings.Join(probs, ", "))
		return 1
	}
	return 0
}
