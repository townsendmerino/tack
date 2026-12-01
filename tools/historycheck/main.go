// Command historycheck is the history tool's live check: it drives one session of a running tack daemon through a list
// of prompts, as a person at the TUI would, and counts what interactive-v1's context settings did and whether the model
// called history: compactions, masked results, stubs naming history, history calls and the size of what each returned.
// It is a count, not a screen: there is no decision rule, and it reports what it saw.
//
//	go run ./tools/historycheck -state DIR -workspace REPO -prompts FILE [-out FILE] [-turn 20m]
//
// The daemon at -state must be running already, with the config it was started on; the session is in plan mode.
// -prompts holds one prompt per line. -out, when given, receives every event of the session as JSON lines.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/tools/gate"
)

func main() {
	state := flag.String("state", "", "the daemon's state directory")
	ws := flag.String("workspace", "", "the repository the session works in")
	promptsFile := flag.String("prompts", "", "one prompt per line")
	outFile := flag.String("out", "", "write the session's events here, one JSON line each")
	turnCap := flag.Duration("turn", 20*time.Minute, "the most a turn may take")
	flag.Parse()
	if *state == "" || *ws == "" || *promptsFile == "" {
		flag.Usage()
		os.Exit(2)
	}
	prompts, err := readPrompts(*promptsFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "historycheck:", err)
		os.Exit(2)
	}
	cell := run(*state, *ws, prompts, *outFile, *turnCap)
	os.Exit(gate.Print(os.Stdout, "historycheck", []gate.Cell{cell}).Exit)
}

func readPrompts(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for l := range strings.SplitSeq(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out, nil
}

// counts is what the session showed, over all its turns.
type counts struct {
	turns, requests, compactions, masked, stubsNamingHistory, summaries int
	historyCalls                                                        []string // each call's input and the size of its result
	stops                                                               []string
}

func run(state, ws string, prompts []string, outFile string, turnCap time.Duration) gate.Cell {
	cell := gate.Cell{Name: ws}
	c, err := daemon.Dial(state, proto.ClientInfo{Name: "historycheck", Version: "0"}, nil, 0)
	if err != nil {
		cell.Outcome, cell.Detail = gate.Inconclusive, "no daemon: "+err.Error()
		return cell
	}
	defer c.Close()
	var out *bufio.Writer
	if outFile != "" {
		f, err := os.Create(outFile)
		if err != nil {
			cell.Outcome, cell.Detail = gate.Inconclusive, err.Error()
			return cell
		}
		defer f.Close()
		out = bufio.NewWriter(f)
		defer out.Flush()
	}
	events := make(chan proto.Event, 4096)
	c.OnEvent = func(p proto.SessionEventParams) { events <- p.Event }
	var sess proto.SessionNewResult
	if err := c.Call(proto.MethodSessionNew, proto.SessionNewParams{Workspace: ws, Model: "main", Mode: proto.ModePlan}, &sess); err != nil {
		cell.Outcome, cell.Detail = gate.Inconclusive, "session/new: "+err.Error()
		return cell
	}
	if err := c.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sess.Session}, nil); err != nil {
		cell.Outcome, cell.Detail = gate.Inconclusive, "subscribe: "+err.Error()
		return cell
	}
	var n counts
	calls := map[string]string{} // history call id: its input
	for i, p := range prompts {
		start := time.Now()
		fmt.Fprintf(os.Stderr, "historycheck: turn %d of %d at %s: %.70s\n", i+1, len(prompts), start.Format("15:04:05"), p)
		if err := c.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sess.Session,
			Content: []proto.ContentBlock{proto.Text(p)}}, nil); err != nil {
			cell.Outcome, cell.Detail = gate.Inconclusive, fmt.Sprintf("prompt %d: %v", i+1, err)
			return cell
		}
		n.turns++
	turn:
		for {
			select {
			case ev := <-events:
				if out != nil {
					b, _ := json.Marshal(ev)
					out.Write(append(b, '\n'))
				}
				v, err := ev.Decode()
				if err != nil {
					continue
				}
				switch e := v.(type) {
				case proto.RequestSent:
					if e.Request > 0 {
						n.requests++
					}
				case proto.Compaction:
					n.compactions++
					n.masked += len(e.Masked)
					for _, m := range e.Masked {
						if strings.Contains(m.Stub, "call history with request") {
							n.stubsNamingHistory++
						}
					}
					if e.Summary != "" {
						n.summaries++
					}
				case proto.ToolCall:
					if e.Name == "history" {
						calls[e.ID] = string(e.Input)
					}
				case proto.ToolFinished:
					if in, ok := calls[e.ID]; ok {
						n.historyCalls = append(n.historyCalls, fmt.Sprintf("turn %d %s -> %d bytes: %.100q", i+1, in, len(e.Result), e.Result))
					}
				case proto.TurnEnd:
					n.stops = append(n.stops, e.StopReason)
					fmt.Fprintf(os.Stderr, "historycheck: turn %d ended %s after %s\n", i+1, e.StopReason, time.Since(start).Round(time.Second))
					break turn
				}
			case <-time.After(turnCap):
				cell.Outcome, cell.Detail = gate.Inconclusive, fmt.Sprintf("turn %d: no turn.end within %s", i+1, turnCap)
				return cell
			}
		}
	}
	cell.Outcome = gate.OK
	cell.Fields = []gate.Field{gate.F("session", sess.Session), gate.F("turns", n.turns), gate.F("requests", n.requests),
		gate.F("compactions", n.compactions), gate.F("masked", n.masked), gate.F("stubs_naming_history", n.stubsNamingHistory),
		gate.F("summaries", n.summaries), gate.F("history_calls", len(n.historyCalls)), gate.F("stops", strings.Join(n.stops, ","))}
	for _, h := range n.historyCalls { // the gate prints a passing cell's fields, not its detail
		fmt.Println("history call:", h)
	}
	return cell
}
