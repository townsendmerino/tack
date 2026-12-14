package main

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/townsendmerino/tack/internal/config"
)

// serversCmd is `tack servers list [-config FILE]` (DESIGN §10).
func serversCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: tack servers list [-config FILE]")
		return exitUsage
	}
	sub := args[0]
	if sub != "list" {
		fmt.Fprintf(stderr, "tack servers: unknown command %q; want list\n", sub)
		return exitUsage
	}
	fs := flag.NewFlagSet("servers list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default ~/.config/tack/config.toml)")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		return exitUsage
	}
	cfg, _, _, err := daemonConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack servers:", err)
		return exitError
	}
	return printServers(cfg, stdout)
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
