package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/trace"
)

// reportTrace prints the per-arm T4 trace summary table from each run's events.jsonl: wall-time split (model, tools,
// perm wait, other), prefix losses & re-prefilled tokens, peak prompt tokens, compactions, and window_full stops.
func reportTrace(w io.Writer, j *jobData) {
	fmt.Fprintln(w, "\nTrace summary (per arm):")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ARM\tRUNS\tMODEL\tTOOLS\tPERM\tPREFIX_LOSS\tREPREFILL_TOK\tPEAK_PROMPT\tCOMPACT\tWIN_FULL")
	for _, a := range j.armOrder {
		var (
			runs, losses, reprefill, peakPrompt, compactions, winFull int
			modelMS, toolMS, permMS                                   int64
		)
		for i := range j.arms[a] {
			evs, err := readEventLog(filepath.Join(j.dirs[a][i], "events.jsonl"))
			if err != nil || len(evs) == 0 {
				continue
			}
			runs++
			sum := trace.Summarize(trace.Build(proto.SessionID(fmt.Sprintf("task-%d", j.arms[a][i].Task)), evs, nil))
			modelMS += sum.ModelMS
			toolMS += sum.ToolMS
			permMS += sum.PermWaitMS
			losses += sum.PrefixLosses
			reprefill += sum.RePrefilledTokens
			if sum.PeakPrompt > peakPrompt {
				peakPrompt = sum.PeakPrompt
			}
			compactions += sum.Compactions
			winFull += sum.WindowFullStops
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\n",
			a, runs, fmtDurMS(modelMS), fmtDurMS(toolMS), fmtDurMS(permMS),
			losses, reprefill, peakPrompt, compactions, winFull)
	}
	_ = tw.Flush()
}

func readEventLog(path string) ([]proto.Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var evs []proto.Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var ev proto.Event
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Type != "" {
			evs = append(evs, ev)
		}
	}
	return evs, sc.Err()
}

func fmtDurMS(ms int64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dms", ms)
}
