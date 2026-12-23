package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// argSpec describes a subcommand's usage line and positional argument bounds for parseFlags.
type argSpec struct {
	cmd     string
	usage   string
	minArgs int
	maxArgs int // -1 for unbounded
	missing string
}

// isBoolFlag reports whether f is a boolean flag on its FlagSet (takes no separate value token).
func isBoolFlag(f *flag.Flag) bool {
	if f == nil || f.Value == nil {
		return false
	}
	bf, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && bf.IsBoolFlag()
}

// interspersedArgs permutes flag tokens ahead of positional arguments so flags placed after positional arguments are
// parsed by flag.FlagSet.Parse, stopping permutation at "--".
func interspersedArgs(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out := make([]string, 0, len(flags)+1+len(pos)+len(args)-i-1)
			out = append(out, flags...)
			out = append(out, "--")
			out = append(out, pos...)
			out = append(out, args[i+1:]...)
			return out
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		trimmed := a[1:]
		if strings.HasPrefix(trimmed, "-") {
			trimmed = trimmed[1:]
		}
		name, _, hasEq := strings.Cut(trimmed, "=")
		if name == "h" || name == "help" {
			flags = append(flags, a)
			continue
		}
		f := fs.Lookup(name)
		flags = append(flags, a)
		if f != nil && !hasEq && !isBoolFlag(f) && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(flags, pos...)
}

// parseFlags permutes and parses args with fs, writing `-h` / `--help` help to stdout with exitOK (and no duplicate
// usage lines), and reporting flag errors, unexpected arguments, or missing positional arguments on stderr with
// exitUsage.
func parseFlags(fs *flag.FlagSet, args []string, spec argSpec, stdout, stderr io.Writer) (int, bool) {
	var errBuf bytes.Buffer
	fs.SetOutput(&errBuf)
	fs.Usage = func() {}
	err := fs.Parse(interspersedArgs(fs, args))
	if errors.Is(err, flag.ErrHelp) {
		printFlagHelp(fs, spec.usage, stdout)
		return exitOK, false
	}
	if err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		fmt.Fprintf(stderr, "%s: %s\nusage: %s\n", spec.cmd, msg, spec.usage)
		return exitUsage, false
	}
	if spec.maxArgs >= 0 && fs.NArg() > spec.maxArgs {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\nusage: %s\n", spec.cmd, fs.Arg(spec.maxArgs), spec.usage)
		return exitUsage, false
	}
	if fs.NArg() < spec.minArgs {
		if spec.missing != "" {
			fmt.Fprintln(stderr, spec.missing)
		} else {
			fmt.Fprintf(stderr, "usage: %s\n", spec.usage)
		}
		return exitUsage, false
	}
	return exitOK, true
}

func printFlagHelp(fs *flag.FlagSet, usageLine string, out io.Writer) {
	fmt.Fprintf(out, "usage: %s\n", usageLine)
	hasAny := false
	fs.VisitAll(func(*flag.Flag) { hasAny = true })
	if hasAny {
		fmt.Fprintln(out)
		fs.SetOutput(out)
		fs.PrintDefaults()
	}
}

// splitGroupArgs extracts leading `-config` flags and `-h`/`--help`/`help` before a subcommand group's verb (such as
// `tack daemon` or `tack sessions`), forwarding any leading `-config` flag into the subcommand's arguments.
func splitGroupArgs(cmd, usageLine string, args []string, stdout, stderr io.Writer) (sub string, subArgs []string, code int, done bool) {
	var preFlags []string
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" || a == "-" || !strings.HasPrefix(a, "-") {
			break
		}
		switch {
		case a == "-h" || a == "--h" || a == "-help" || a == "--help":
			fmt.Fprintf(stdout, "usage: %s\n", usageLine)
			return "", nil, exitOK, true
		case a == "-config" || a == "--config":
			if i+1 >= len(args) {
				fmt.Fprintf(stderr, "%s: flag needs an argument: %s\nusage: %s\n", cmd, a, usageLine)
				return "", nil, exitUsage, true
			}
			preFlags = append(preFlags, "-config", args[i+1])
			i += 2
		case strings.HasPrefix(a, "-config=") || strings.HasPrefix(a, "--config="):
			_, val, _ := strings.Cut(a, "=")
			preFlags = append(preFlags, "-config", val)
			i++
		default:
			fmt.Fprintf(stderr, "%s: unknown flag %q\nusage: %s\n", cmd, a, usageLine)
			return "", nil, exitUsage, true
		}
	}
	rest := args[i:]
	if len(rest) == 0 {
		fmt.Fprintf(stderr, "usage: %s\n", usageLine)
		return "", nil, exitUsage, true
	}
	if rest[0] == "help" {
		if len(rest) == 1 {
			fmt.Fprintf(stdout, "usage: %s\n", usageLine)
			return "", nil, exitOK, true
		}
		if len(rest) > 2 {
			fmt.Fprintf(stderr, "%s help: unexpected argument %q\nusage: %s\n", cmd, rest[2], usageLine)
			return "", nil, exitUsage, true
		}
		return rest[1], []string{"-h"}, 0, false
	}
	out := make([]string, 0, len(preFlags)+len(rest)-1)
	out = append(out, preFlags...)
	out = append(out, rest[1:]...)
	return rest[0], out, 0, false
}
