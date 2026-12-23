package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/halt"
	"github.com/townsendmerino/tack/internal/sandbox"
)

// sweep is sweepTarget; tests replace it, so that no test signals a real process.
var sweep = sweepTarget

// haltCmd is `tack halt` (DESIGN §6.6). It creates the HALT file, which every running tack watches, then sweeps each
// registered session's sandbox (internal/halt.Targets): only processes carrying that session's mark that started after
// it did, and nothing at all when the selection looks wrong (sandbox.Plan). With -dry-run it changes nothing and lists
// what each sweep would kill. It must work when nothing else does, so a config it cannot read falls back to any raw
// top-level state_dir in the file alongside the default state directory, with a warning.
func haltCmd(args []string, stdout, stderr io.Writer) int {
	const haltUsage = "tack halt [-reason TEXT] [-dry-run] [-config FILE]"
	fs := flag.NewFlagSet("halt", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	reason := fs.String("reason", "", "why, recorded in each halted session's log")
	dryRun := fs.Bool("dry-run", false, "halt nothing and kill nothing: list what each session's sweep would kill")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack halt", usage: haltUsage, minArgs: 0, maxArgs: 0}, stdout, stderr); !ok {
		return code
	}
	dirs, err := haltStateDirs(*cfgPath, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "tack halt:", err)
		return exitError
	}
	code := exitOK
	if !*dryRun {
		for _, dir := range dirs {
			was, err := halt.Halt(dir, "tack halt", *reason)
			if err != nil {
				fmt.Fprintln(stderr, "tack halt:", err)
				return exitError
			}
			state := "halted"
			if was {
				state = "already halted"
			}
			fmt.Fprintf(stdout, "tack is %s (%s); tack resume lifts it.\n", state, halt.Path(dir))
		}
	}
	type namedTarget struct {
		session string
		target  sandbox.Target
	}
	var allTargets []namedTarget
	for _, dir := range dirs {
		targets, err := halt.Targets(dir)
		if err != nil {
			fmt.Fprintln(stderr, "tack halt: reading the sessions to sweep:", err)
			return exitError
		}
		sessions := make([]string, 0, len(targets))
		for s := range targets {
			sessions = append(sessions, s)
		}
		sort.Strings(sessions)
		for _, s := range sessions {
			allTargets = append(allTargets, namedTarget{session: s, target: targets[s]})
		}
	}
	if len(allTargets) == 0 {
		fmt.Fprintln(stdout, "no sessions are registered, so there is nothing to sweep")
	}
	for _, nt := range allTargets {
		s, t := nt.session, nt.target
		r, err := sweep(t, *dryRun)
		switch {
		case err != nil:
			fmt.Fprintf(stderr, "tack halt: session %s: the sweep failed: %v\n", s, err)
			code = exitError
		case r.Refused != "":
			fmt.Fprintf(stdout, "session %s: REFUSED, nothing killed: %s\n", s, r.Refused)
			list(stdout, r.Older)
			if len(r.Older) == 0 {
				list(stdout, r.Kill)
			}
			code = exitError
		case *dryRun:
			fmt.Fprintf(stdout, "session %s (since %s): would kill %d process(es)\n", s, t.Since.Format(time.RFC3339), len(r.Kill))
			list(stdout, r.Kill)
		default:
			fmt.Fprintf(stdout, "session %s: %d process(es) killed\n", s, r.Killed)
		}
	}
	return code
}

func list(w io.Writer, ps []sandbox.Proc) {
	for _, p := range ps {
		fmt.Fprintf(w, "  pid %d  %s  started %s\n", p.PID, p.Name, p.Start.Format(time.RFC3339))
	}
}

// resumeCmd is `tack resume`: it removes the HALT file.
func resumeCmd(args []string, stdout, stderr io.Writer) int {
	const resumeUsage = "tack resume [-config FILE]"
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if code, ok := parseFlags(fs, args, argSpec{cmd: "tack resume", usage: resumeUsage, minArgs: 0, maxArgs: 0}, stdout, stderr); !ok {
		return code
	}
	dirs, err := haltStateDirs(*cfgPath, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "tack resume:", err)
		return exitError
	}
	anyWas := false
	for _, dir := range dirs {
		was, err := halt.Resume(dir)
		if err != nil {
			fmt.Fprintln(stderr, "tack resume:", err)
			return exitError
		}
		if was {
			anyWas = true
		}
	}
	if anyWas {
		fmt.Fprintln(stdout, "tack resumed")
	} else {
		fmt.Fprintln(stdout, "tack was not halted")
	}
	return exitOK
}

// haltStateDirs returns the state directory the config names, or when the config cannot be loaded, both any top-level
// `state_dir = "..."` extracted from the raw file and the platform's default StateDir (deduplicated) so a running
// daemon in a custom state_dir is never missed when config.toml has a syntax error or typo.
func haltStateDirs(cfgPath string, stderr io.Writer) ([]string, error) {
	if cfgPath == "" {
		p, err := config.Path()
		if err != nil {
			return nil, err
		}
		cfgPath = p
	}
	cfg, err := config.Load(cfgPath)
	if err == nil {
		if cfg.StateDir != "" {
			return []string{cfg.StateDir}, nil
		}
		d, err := config.StateDir()
		if err != nil {
			return nil, err
		}
		return []string{d}, nil
	}
	rawDir := scanRawStateDir(cfgPath)
	defDir, defErr := config.StateDir()
	if rawDir != "" {
		if defErr == nil && filepath.Clean(rawDir) != filepath.Clean(defDir) {
			fmt.Fprintf(stderr, "tack: warning: %v; using both %s and %s\n", err, rawDir, defDir)
			return []string{rawDir, defDir}, nil
		}
		fmt.Fprintf(stderr, "tack: warning: %v; using state directory %s\n", err, rawDir)
		return []string{rawDir}, nil
	}
	fmt.Fprintf(stderr, "tack: warning: %v; using the default state directory\n", err)
	if defErr != nil {
		return nil, defErr
	}
	return []string{defDir}, nil
}

// scanRawStateDir scans a potentially broken TOML file for a top-level `state_dir = "..."` or `'...'` setting,
// expanding a leading `~/`.
func scanRawStateDir(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			break // left the top-level TOML table
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok || strings.TrimSpace(key) != "state_dir" {
			continue
		}
		parsed := parseTOMLStringValue(strings.TrimSpace(val))
		if parsed == "" {
			continue
		}
		if slices.Contains(strings.Split(parsed, string(filepath.Separator)), "..") {
			continue
		}
		if rest, ok := strings.CutPrefix(parsed, "~/"); ok {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				parsed = filepath.Join(home, rest)
			}
		}
		return filepath.Clean(parsed)
	}
	return ""
}

func parseTOMLStringValue(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '"':
		esc := false
		for i := 1; i < len(s); i++ {
			if esc {
				esc = false
				continue
			}
			if s[i] == '\\' {
				esc = true
				continue
			}
			if s[i] == '"' {
				if v, err := strconv.Unquote(s[:i+1]); err == nil {
					return v
				}
				return ""
			}
		}
	case '\'':
		if end := strings.IndexByte(s[1:], '\''); end >= 0 {
			return s[1 : 1+end]
		}
	}
	return ""
}
