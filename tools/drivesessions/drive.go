package main

import (
	"fmt"
	"io"
	"time"

	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/proto"
)

// turnResult is what one scripted turn did.
type turnResult struct {
	Prompt      string  `json:"prompt"`
	Stop        string  `json:"stop"` // the turn's stop reason, or "cap" when the driver cancelled it at -turn
	Requests    int     `json:"requests"`
	PeakPrompt  int     `json:"peak_prompt"` // the largest prompt, in tokens, the server reported in the turn
	Compactions int     `json:"compactions"`
	Seconds     float64 `json:"seconds"`
}

// convResult is what one conversation did. Err, when set, is why it stopped before its last prompt.
type convResult struct {
	Name      string          `json:"name"`
	Repo      string          `json:"repo"`
	Rev       string          `json:"rev"`
	Scripted  int             `json:"scripted"` // the prompts the suite gives it, sent or not
	Workspace string          `json:"workspace"`
	Session   proto.SessionID `json:"session,omitempty"`
	Turns     []turnResult    `json:"turns"`
	Err       string          `json:"error,omitempty"`
	// fatal is an Err after which no later conversation can run either: the daemon halted, or the connection closed.
	fatal bool
}

// driveOptions are the driver's pacing and limits.
type driveOptions struct {
	TurnCap   time.Duration // the most a turn may take before the driver cancels it
	Gap       time.Duration // the pause between one turn's end and the next prompt, as a person reading would take
	Heartbeat time.Duration // how often a progress line is written while a turn runs
	Started   time.Time     // when the whole run started, repeated in every progress line
	Index     string        // "2/5": this conversation's place in the suite, for progress lines
}

// cancelWait is how long the driver waits for turn.end after it cancels a turn that ran past its cap.
const cancelWait = 2 * time.Minute

// driveConversation runs conv in a new plan-mode session in workspace ws, one prompt per turn, each sent only after
// the previous turn's turn.end. events must carry the session/event notifications of cl, in order; the driver reads
// only the session it made. A permission request is denied, so the driver never waits on a person: plan mode should
// ask none. A turn that ends halted, or runs past opt.TurnCap and does not end within cancelWait of its cancel, ends
// the conversation; any other stop reason goes on to the next prompt, as a person would.
func driveConversation(cl *core.Client, events <-chan proto.SessionEventParams, conv conversation, ws string, opt driveOptions, log io.Writer) convResult {
	res := convResult{Name: conv.Name, Repo: conv.Repo, Rev: conv.Rev, Scripted: len(conv.Prompts), Workspace: ws, Turns: []turnResult{}}
	var sess proto.SessionNewResult
	if err := cl.Call(proto.MethodSessionNew, proto.SessionNewParams{Workspace: ws, Model: "main", Mode: proto.ModePlan}, &sess); err != nil {
		res.Err = "session/new: " + err.Error()
		return res
	}
	res.Session = sess.Session
	if err := cl.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sess.Session}, nil); err != nil {
		res.Err = "session/subscribe: " + err.Error()
		return res
	}
	fmt.Fprintf(log, "drivesessions: conversation %s %s: session %s in %s\n", opt.Index, conv.Name, sess.Session, ws)
	for i, p := range conv.Prompts {
		if i > 0 && opt.Gap > 0 {
			time.Sleep(opt.Gap)
		}
		tr, err, fatal := driveTurn(cl, events, sess.Session, p, fmt.Sprintf("%s %s turn %d/%d", opt.Index, conv.Name, i+1, len(conv.Prompts)), opt, log)
		res.Turns = append(res.Turns, tr)
		if err != "" {
			res.Err, res.fatal = fmt.Sprintf("turn %d: %s", i+1, err), fatal
			return res
		}
	}
	return res
}

// driveTurn sends one prompt and waits for its turn.end. It returns the turn's record, and why the conversation must
// stop ("" to go on), and whether that also stops every later conversation.
func driveTurn(cl *core.Client, events <-chan proto.SessionEventParams, sess proto.SessionID, prompt, label string, opt driveOptions, log io.Writer) (turnResult, string, bool) {
	tr := turnResult{Prompt: prompt}
	start := time.Now()
	fmt.Fprintf(log, "drivesessions: %s started %s (run started %s): %.80s\n", label, start.Format("15:04:05"), opt.Started.Format("15:04"), prompt)
	if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{Session: sess, Content: []proto.ContentBlock{proto.Text(prompt)}}, nil); err != nil {
		return tr, "session/prompt: " + err.Error(), false
	}
	beat := time.NewTicker(opt.Heartbeat)
	defer beat.Stop()
	capped := time.After(opt.TurnCap)
	var cancelled <-chan time.Time
	last := 0
	for {
		select {
		case p, ok := <-events:
			if !ok {
				return tr, "the connection to the daemon closed", true
			}
			if p.Session != sess {
				continue
			}
			v, err := p.Event.Decode()
			if err != nil {
				continue
			}
			switch e := v.(type) {
			case proto.RequestSent:
				if e.Request > 0 { // request 0 is the summarizer's
					tr.Requests++
				}
			case proto.Usage:
				if e.Request > 0 {
					last = e.Prompt
					tr.PeakPrompt = max(tr.PeakPrompt, e.Prompt)
				}
			case proto.Compaction:
				tr.Compactions++
			case proto.PermissionRequested:
				fmt.Fprintf(log, "drivesessions: %s: denying a permission request for %s\n", label, e.Tool)
				if err := cl.Call(proto.MethodPermissionRespond, proto.PermissionRespondParams{Session: sess, ID: e.ID, Seq: p.Event.Seq,
					Decision: proto.DecisionDeny, Note: "drivesessions answers no to every request"}, nil); err != nil {
					return tr, "permission/respond: " + err.Error(), false
				}
			case proto.TurnEnd:
				tr.Seconds = time.Since(start).Seconds()
				if tr.Stop == "" {
					tr.Stop = e.StopReason
				}
				fmt.Fprintf(log, "drivesessions: %s ended %s after %s: %d requests, peak prompt %d\n", label, tr.Stop,
					time.Since(start).Round(time.Second), tr.Requests, tr.PeakPrompt)
				if e.StopReason == proto.StopHalted {
					return tr, "the daemon is halted", true
				}
				if tr.Stop == "cap" {
					return tr, fmt.Sprintf("ran past %s and was cancelled", opt.TurnCap), false
				}
				return tr, "", false
			}
		case <-beat.C:
			fmt.Fprintf(log, "drivesessions: %s running %s (run started %s, %s ago): %d requests, last prompt %d\n", label,
				time.Since(start).Round(time.Second), opt.Started.Format("15:04"), time.Since(opt.Started).Round(time.Minute), tr.Requests, last)
		case <-capped:
			fmt.Fprintf(log, "drivesessions: %s ran past %s: cancelling it\n", label, opt.TurnCap)
			tr.Stop = "cap"
			if err := cl.Call(proto.MethodSessionCancel, proto.SessionCancelParams{Session: sess}, nil); err != nil {
				return tr, "session/cancel: " + err.Error(), false
			}
			cancelled = time.After(cancelWait)
		case <-cancelled:
			tr.Seconds = time.Since(start).Seconds()
			return tr, fmt.Sprintf("no turn.end within %s of cancelling it", cancelWait), true // the session is still busy
		}
	}
}
