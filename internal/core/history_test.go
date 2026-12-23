package core

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestHistoryReadsOnlyItsOwnSession: with Options.History, a session's history tool searches that session's own log.
// Session A says a word; session B, asked the same word through history, finds nothing of it, and session A finds it.
func TestHistoryReadsOnlyItsOwnSession(t *testing.T) {
	f := newFixture(t,
		goinfertest.Says("noted"),
		goinfertest.Calls("", "h1", "history", `{"words":"quokka"}`), goinfertest.Says("B is done"),
		goinfertest.Calls("", "h2", "history", `{"words":"quokka"}`), goinfertest.Says("A is done"))
	f.core.opt.History = true
	a, b := f.session(t), f.session(t)
	for _, sid := range []proto.SessionID{a, b} {
		f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sid}, nil)
	}
	f.prompt(t, a, "The deploy key is under quokka.")
	f.waitTurnEnd(t)
	f.prompt(t, b, "What did I say about the deploy key?") // the word is only in session A
	resultOf := func(evs []proto.Event, id string) string {
		for _, ev := range evs {
			if v, _ := ev.Decode(); ev.Type == proto.EvToolFinished && v.(proto.ToolFinished).ID == id {
				return v.(proto.ToolFinished).Result
			}
		}
		t.Fatalf("no result for %s: %v", id, types(evs))
		return ""
	}
	if r := resultOf(f.waitTurnEnd(t), "h1"); !strings.HasPrefix(r, "nothing in this session's log matches") {
		t.Fatalf("session B read another session's log: %q", r)
	}
	f.prompt(t, a, "What did I say about quokka?")
	if r := resultOf(f.waitTurnEnd(t), "h2"); !strings.Contains(r, "The deploy key is under quokka.") {
		t.Fatalf("session A did not find its own message: %q", r)
	}
}

func requestToolNames(body []byte) []string {
	var req struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if json.Unmarshal(body, &req) != nil {
		return nil
	}
	out := make([]string, 0, len(req.Tools))
	for _, tl := range req.Tools {
		out = append(out, tl.Name)
	}
	return out
}

// TestInteractiveToolsWithoutTouchingBundleV1: Options.History adds todo and read_output (without ask_user) in both
// plan and shell-capable modes; Options.CodeMode adds read_output without todo; and neither (bundle-v1) adds neither.
func TestInteractiveToolsWithoutTouchingBundleV1(t *testing.T) {
	for _, tc := range []struct {
		name     string
		history  bool
		codeMode bool
		mode     proto.Mode
		wantTodo bool
		wantBlob bool
	}{
		{"bundle-v1 plan", false, false, proto.ModePlan, false, false},
		{"bundle-v1 edits", false, false, proto.ModeEdits, false, false},
		{"interactive-v1 plan", true, false, proto.ModePlan, true, true},
		{"interactive-v1 edits", true, false, proto.ModeEdits, true, true},
		{"code-mode alone", false, true, proto.ModeEdits, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, goinfertest.Says("ok"))
			withKit(f)
			f.core.opt.History = tc.history
			f.core.opt.CodeMode = tc.codeMode
			id, err := f.sessionIn(t, gitWorkspace(t, ""), tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.client.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: id}, nil); err != nil {
				t.Fatal(err)
			}
			f.prompt(t, id, "hi")
			f.waitTurnEnd(t)
			got := requestToolNames(f.script.Requests[0])
			if slices.Contains(got, "todo") != tc.wantTodo {
				t.Errorf("tools %v: has todo = %v, want %v", got, slices.Contains(got, "todo"), tc.wantTodo)
			}
			if slices.Contains(got, "read_output") != tc.wantBlob {
				t.Errorf("tools %v: has read_output = %v, want %v", got, slices.Contains(got, "read_output"), tc.wantBlob)
			}
			if slices.Contains(got, "ask_user") {
				t.Errorf("tools %v: unexpected ask_user", got)
			}
		})
	}
}
