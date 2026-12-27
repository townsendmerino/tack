package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/townsendmerino/tack/internal/eval"
	"github.com/townsendmerino/tack/tools/gate"
)

// exitHeld is goinfer's timing_lock.py exit status for "a timed run holds the box".
const exitHeld = 75

func evalCmd(args []string, stdout, stderr io.Writer) int {
	const evalModelsUsage = "tack eval models -manifest FILE -out DIR [-arm NAME] [-fit-only] [-resume] [-reuse-from FILE] [-tack-rev REV]"
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--h", "-help", "--help":
			fmt.Fprintln(stdout, "usage:", evalModelsUsage)
			return exitOK
		case "help":
			if len(args) == 1 || args[1] == "models" {
				return evalCmd([]string{"models", "-h"}, stdout, stderr)
			}
		case "mine":
			return mineCmd(args[1:], stdout, stderr)
		case "pilot":
			return pilotCmd(args[1:], stdout, stderr)
		case "pilot-serve":
			return pilotServeCmd(args[1:], stdout, stderr)
		}
	}
	if len(args) == 0 || args[0] != "models" {
		fmt.Fprintln(stderr, "usage: tack eval models -manifest FILE -out DIR [-arm NAME] [-fit-only] [-resume] [-reuse-from FILE]")
		return exitUsage
	}
	fs := flag.NewFlagSet("eval models", flag.ContinueOnError)
	manifest := fs.String("manifest", "", "the box's E0 manifest (eval/e0/<box>.toml)")
	out := fs.String("out", "", "results directory (durable: not /tmp)")
	arm := fs.String("arm", "", "run only this arm")
	fitOnly := fs.Bool("fit-only", false, "load each arm and record goinfer's plan; nothing is timed (the day fit check)")
	resume := fs.Bool("resume", false, "skip arms in -out/results.jsonl that already have a non-void verdict at the same cell_key")
	reuseFrom := fs.String("reuse-from", "", "prior E0 results.jsonl from which deterministic fit and serve-check phases with matching serve_key may be reused")
	rev := fs.String("tack-rev", "", "the tack commit this binary must have been built from (checked against its build info)")
	if code, ok := parseFlags(fs, args[1:], argSpec{cmd: "tack eval models", usage: evalModelsUsage, minArgs: 0, maxArgs: 0}, stdout, stderr); !ok {
		return code
	}
	if *manifest == "" || *out == "" {
		fmt.Fprintln(stderr, "tack eval models: -manifest and -out are required")
		return exitUsage
	}
	tackRev, err := eval.Revision(*rev)
	if err != nil {
		fmt.Fprintln(stderr, "tack eval models:", err)
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "eval models: not started: "+err.Error()))
		return exitError
	}
	m, err := eval.LoadManifest(*manifest)
	if err != nil {
		fmt.Fprintln(stderr, "tack eval models:", err)
		return exitError
	}
	lock, err := eval.TimingLockPath()
	if err != nil {
		fmt.Fprintln(stderr, "tack eval models:", err)
		return exitError
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	results, err := eval.Run(ctx, eval.Options{Manifest: m, Out: *out, Arm: *arm, FitOnly: *fitOnly,
		Resume: *resume, ReuseFrom: *reuseFrom, TackRev: tackRev, LockPath: lock, Log: stderr})
	if err != nil {
		fmt.Fprintln(stderr, "tack eval models:", err)
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "eval models: "+err.Error()))
		if errors.Is(err, eval.ErrHeld) {
			return exitHeld
		}
		return exitError
	}
	return eval.Summarize(stdout, "eval models", results)
}
