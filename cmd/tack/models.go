package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"text/tabwriter"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/models"
)

// modelsCmd is `tack models list [-server NAME] [-config FILE]` (DESIGN §10).
func modelsCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: tack models list [-server NAME] [-config FILE]")
		return exitUsage
	}
	if args[0] != "list" {
		fmt.Fprintf(stderr, "tack models: unknown command %q; want list\n", args[0])
		return exitUsage
	}
	fl := flag.NewFlagSet("models list", flag.ContinueOnError)
	fl.SetOutput(stderr)
	cfgPath := fl.String("config", "", "config file (default ~/.config/tack/config.toml)")
	srvFlag := fl.String("server", "", "query only this configured server")
	if err := fl.Parse(args[1:]); err != nil || fl.NArg() != 0 {
		return exitUsage
	}
	cfg, _, stateDir, err := daemonConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "tack models:", err)
		return exitError
	}
	names := slices.Sorted(maps.Keys(cfg.Servers))
	if *srvFlag != "" {
		if _, ok := cfg.Servers[*srvFlag]; !ok {
			fmt.Fprintf(stderr, "tack models: no server named %q\n", *srvFlag)
			return exitError
		}
		names = []string{*srvFlag}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	hc := &http.Client{Timeout: 5 * time.Second}

	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SERVER\tMODEL\tWINDOW\tFAST\tSTATUS")
	hadErr := false
	for _, name := range names {
		s := cfg.Servers[name]
		switch {
		case s.Kind == config.KindChild:
			win := "—"
			if s.Ctx > 0 {
				win = fmt.Sprintf("%d", s.Ctx)
			}
			model := s.Model
			if model == "" {
				model = "—"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t—\tconfigured (child; not started)\n", name, model, win)
		case s.OnDemand:
			model := s.Model
			if model == "" {
				model = "—"
			}
			fmt.Fprintf(tw, "%s\t%s\t—\t—\ton-demand (not started)\n", name, model)
		default:
			src, err := models.Open(cfg, name, stateDir, hc)
			if err != nil {
				hadErr = true
				fmt.Fprintf(tw, "%s\t—\t—\t—\terror: %s\n", name, oneLine(err.Error()))
				continue
			}
			srv, err := src.Ensure(ctx)
			if err != nil {
				src.Close()
				hadErr = true
				fmt.Fprintf(tw, "%s\t—\t—\t—\tunreachable: %s\n", name, oneLine(err.Error()))
				continue
			}
			ms, err := srv.Models(ctx)
			src.Close()
			if err != nil {
				hadErr = true
				fmt.Fprintf(tw, "%s\t—\t—\t—\tunreachable: %s\n", name, oneLine(err.Error()))
				continue
			}
			if len(ms) == 0 {
				fmt.Fprintf(tw, "%s\t—\t—\t—\tno models loaded\n", name)
				continue
			}
			for _, m := range ms {
				win := "—"
				if m.ContextWindow > 0 {
					win = fmt.Sprintf("%d", m.ContextWindow)
				}
				fast := m.FastModel
				if fast == "" {
					fast = "—"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\tready\n", name, m.ID, win, fast)
			}
		}
	}
	_ = tw.Flush()
	if hadErr && *srvFlag != "" {
		return exitError
	}
	return exitOK
}
