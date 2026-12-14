package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/townsendmerino/tack/internal/config"
)

// serversCmd is `tack servers list|add` (DESIGN §10).
func serversCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: tack servers list|add [flags]")
		return exitUsage
	}
	switch args[0] {
	case "list":
		return serversListCmd(args[1:], stdout, stderr)
	case "add":
		return serversAddCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tack servers: unknown command %q; want list or add\n", args[0])
		return exitUsage
	}
}

func serversListCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("servers list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	cfg, _, _, err := daemonConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers:", err)
		return exitError
	}
	return printServers(cfg, stdout)
}

func serversAddCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("servers add", flag.ContinueOnError)
	fl.SetOutput(stderr)
	cfgFlag := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	kind := fl.String("kind", config.KindRemote, "server kind: goinfer-remote, openai-remote or goinfer-child")
	url := fl.String("url", "", "server URL (for goinfer-remote and openai-remote)")
	model := fl.String("model", "", "model id to request")
	tokenFile := fl.String("token-file", "", "bearer token file (mode 0600)")
	onDemand := fl.Bool("on-demand", false, "remote server is tack serve on demand")
	binary := fl.String("binary", "", "path to goinfer-serve (for goinfer-child)")
	modelPath := fl.String("model-path", "", "path to model checkpoint (for goinfer-child)")
	ctxSize := fl.Int("ctx", 0, "context window size (for goinfer-child)")
	fallback := fl.String("fallback", "", "fallback server name under memory pressure (for goinfer-child)")
	if err := fl.Parse(args); err != nil || fl.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: tack servers add [flags] <name>")
		return exitUsage
	}
	name := fl.Arg(0)
	if !validServerName(name) {
		fmt.Fprintf(stderr, "tack servers add: %q is not a valid server name (use letters, digits, - or _)\n", name)
		return exitUsage
	}

	cfgPath := *cfgFlag
	if cfgPath == "" {
		p, err := config.Path()
		if err != nil {
			fmt.Fprintln(stderr, "tack servers add:", err)
			return exitError
		}
		cfgPath = p
	}
	if abs, err := filepath.Abs(cfgPath); err == nil {
		cfgPath = abs
	}

	existing, err := os.ReadFile(cfgPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	var existingMain string
	if err == nil {
		cfg, loadErr := config.LoadSession(cfgPath)
		if loadErr != nil {
			fmt.Fprintln(stderr, "tack servers add:", loadErr)
			return exitError
		}
		if _, dup := cfg.Servers[name]; dup {
			fmt.Fprintf(stderr, "tack servers add: server %q already exists in %s\n", name, cfgPath)
			return exitError
		}
		// If the config had a single server with an implicit main, make main explicit before adding a second server.
		if len(cfg.Servers) == 1 && !hasTopLevelMain(existing) {
			existingMain = cfg.Main
		}
	}

	var block bytes.Buffer
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		block.WriteByte('\n')
	}
	if len(existing) > 0 {
		block.WriteByte('\n')
	}
	fmt.Fprintf(&block, "[servers.%s]\n", name)
	fmt.Fprintf(&block, "kind = %q\n", *kind)
	if *model != "" {
		fmt.Fprintf(&block, "model = %q\n", *model)
	}
	if *url != "" {
		fmt.Fprintf(&block, "url = %q\n", *url)
	}
	if *tokenFile != "" {
		fmt.Fprintf(&block, "token_file = %q\n", *tokenFile)
	}
	if *onDemand {
		fmt.Fprintln(&block, "on_demand = true")
	}
	if *binary != "" {
		fmt.Fprintf(&block, "binary = %q\n", *binary)
	}
	if *modelPath != "" {
		fmt.Fprintf(&block, "model_path = %q\n", *modelPath)
	}
	if *ctxSize > 0 {
		fmt.Fprintf(&block, "ctx = %d\n", *ctxSize)
	}
	if *fallback != "" {
		fmt.Fprintf(&block, "fallback = %q\n", *fallback)
	}

	var prefix []byte
	if existingMain != "" {
		prefix = fmt.Appendf(nil, "main = %q\n", existingMain)
	}
	updated := append(prefix, existing...)
	updated = append(updated, block.Bytes()...)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	tmp, err := os.CreateTemp(filepath.Dir(cfgPath), ".config-*.toml")
	if err != nil {
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(updated); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	// Validate the full resulting config before replacing cfgPath.
	if _, err := config.LoadSession(tmpPath); err != nil {
		os.Remove(tmpPath)
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	if err := os.Rename(tmpPath, cfgPath); err != nil {
		os.Remove(tmpPath)
		fmt.Fprintln(stderr, "tack servers add:", err)
		return exitError
	}
	fmt.Fprintf(stdout, "tack servers: added %s (%s) to %s\n", name, *kind, cfgPath)
	return exitOK
}

func hasTopLevelMain(b []byte) bool {
	for line := range strings.SplitSeq(string(b), "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			return false // past top-level keys
		}
		if rest, ok := strings.CutPrefix(t, "main"); ok && (strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t") || strings.HasPrefix(rest, "=")) {
			return true
		}
	}
	return false
}

func validServerName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func printServers(cfg *config.Config, stdout io.Writer) int {
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tROLE\tKIND\tMODEL\tTARGET\tNOTES")
	for _, name := range slices.Sorted(maps.Keys(cfg.Servers)) {
		s := cfg.Servers[name]
		role := "—"
		if name == cfg.Main {
			role = "main"
		}
		model := s.Model
		if model == "" {
			model = "—"
		}
		target := serverTarget(s)
		notes := serverNotes(s)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", name, role, s.Kind, model, target, notes)
	}
	_ = tw.Flush()
	return exitOK
}

func serverTarget(s config.Server) string {
	switch s.Kind {
	case config.KindChild:
		if s.Ctx > 0 {
			return fmt.Sprintf("%s (ctx %d)", s.ModelPath, s.Ctx)
		}
		return s.ModelPath
	default:
		return s.URL
	}
}

func serverNotes(s config.Server) string {
	var parts []string
	if s.OnDemand {
		parts = append(parts, "on-demand")
	}
	if s.Fallback != "" {
		parts = append(parts, "fallback="+s.Fallback)
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, ", ")
}
