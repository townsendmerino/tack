package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"

	"github.com/townsendmerino/tack/internal/proto"
)

const editRunnerUpFloor = 0.20

// reportInterp prints a per-arm post-retrieval interpretability table over failing runs:
// failing runs partitioned by saw_gold_symbol (when -mirrors supplies gs), post-retrieval
// requests carrying usage.interp, edit_runner_up_turns (non-edit choices where edit or write
// received >= 0.20 tool-vote probability), and mean block salience over gold-bearing tool results.
func reportInterp(w io.Writer, j *jobData, gs goldSeer) {
	fmt.Fprintln(w, "\nPost-retrieval interpretability summary (failing runs, per arm):")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ARM\tFAIL_RUNS\tSAW_GOLD\tNO_GOLD\tINTERP_TURNS\tEDIT_RUNNER_UP\tGOLD_BLOCK_SALIENCE")

	for _, a := range j.armOrder {
		var (
			failRuns, sawGold, noGold      int
			interpTurns, editRunnerUpTurns int
			goldSalienceSum                float64
			goldSalienceTurns              int
		)
		for i, r := range j.arms[a] {
			if r.Pass {
				continue
			}
			failRuns++
			evPath := filepath.Join(j.dirs[a][i], "events.jsonl")
			evs, err := readEventLog(evPath)
			if err != nil {
				continue
			}

			var byReq []int
			firstGoldReq := 1 // without -mirrors, evaluate all turns
			if gs != nil {
				if byReq, err = gs.seenByReq(r, evPath); err == nil {
					firstGoldReq = 0
					for ri, seen := range byReq {
						if seen > 0 {
							firstGoldReq = ri + 1
							break
						}
					}
					if firstGoldReq > 0 {
						sawGold++
					} else {
						noGold++
					}
				}
			}
			if gs != nil && firstGoldReq == 0 {
				continue
			}

			// Collect tool_use IDs whose tool.finished introduced new gold lines when byReq is known.
			goldToolIDs := map[string]bool{}
			if len(byReq) > 0 {
				curReq := 0
				prevSeen := 0
				var reqCalls []string
				flushReq := func(reqIdx int) {
					if reqIdx >= 1 && reqIdx <= len(byReq) && byReq[reqIdx-1] > prevSeen {
						for _, id := range reqCalls {
							goldToolIDs[id] = true
						}
						prevSeen = byReq[reqIdx-1]
					}
					reqCalls = reqCalls[:0]
				}
				for _, ev := range evs {
					switch ev.Type {
					case proto.EvRequestSent:
						var rs proto.RequestSent
						if json.Unmarshal(ev.Payload, &rs) == nil && rs.Request > 0 {
							flushReq(curReq)
							curReq = rs.Request
						}
					case proto.EvToolCall:
						var tc proto.ToolCall
						if json.Unmarshal(ev.Payload, &tc) == nil && tc.ID != "" {
							reqCalls = append(reqCalls, tc.ID)
						}
					}
				}
				flushReq(curReq)
			}

			for _, ev := range evs {
				if ev.Type != proto.EvUsage {
					continue
				}
				var u proto.Usage
				if json.Unmarshal(ev.Payload, &u) != nil || u.Request < firstGoldReq || u.Interp == nil {
					continue
				}
				interpTurns++
				chosen := u.Interp.ChosenTool
				if chosen != "edit" && chosen != "write" {
					editMass := 0.0
					for _, v := range u.Interp.Votes {
						if v.Tool == "edit" || v.Tool == "write" {
							editMass += v.Prob
						}
					}
					if editMass >= editRunnerUpFloor {
						editRunnerUpTurns++
					}
				}
				if len(goldToolIDs) > 0 && len(u.Interp.Blocks) > 0 {
					var turnGold float64
					matched := false
					for _, b := range u.Interp.Blocks {
						if b.ToolUseID != "" && goldToolIDs[b.ToolUseID] {
							turnGold += b.Salience
							matched = true
						}
					}
					if matched {
						goldSalienceSum += turnGold
						goldSalienceTurns++
					}
				}
			}
		}

		sawStr, noStr := "—", "—"
		if gs != nil {
			sawStr = fmt.Sprintf("%d", sawGold)
			noStr = fmt.Sprintf("%d", noGold)
		}
		goldSalStr := "—"
		if goldSalienceTurns > 0 {
			goldSalStr = fmt.Sprintf("%.4f (%d)", goldSalienceSum/float64(goldSalienceTurns), goldSalienceTurns)
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%d\t%d\t%s\n",
			a, failRuns, sawStr, noStr, interpTurns, editRunnerUpTurns, goldSalStr)
	}
	_ = tw.Flush()
}
