package loop

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestASteerEntersAfterTheToolResults: steering sent while the turn runs enters the next request after the results that
// answer the response before it, in the same user message, never before them; it is recorded as user.steer, and the
// log rebuilds the same conversation.
func TestASteerEntersAfterTheToolResults(t *testing.T) {
	h := newHarness(t, Budget{},
		goinfertest.Calls("", "t1", "grep", `{"pattern":"func applyTokenBudget"}`),
		goinfertest.Says("Looking at tests instead."))
	if stop, err := steeredTurn(t, h, "Where is applyTokenBudget?", "look at the tests instead"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("stop %q, %v", stop, err)
	}
	if len(h.script.Requests) != 2 {
		t.Fatalf("%d requests", len(h.script.Requests))
	}
	var req struct {
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(h.script.Requests[1], &req); err != nil {
		t.Fatal(err)
	}
	last := req.Messages[len(req.Messages)-1].Content
	if len(last) != 2 || last[0]["type"] != "tool_result" || last[1]["type"] != "text" || last[1]["text"] != "look at the tests instead" {
		t.Fatalf("the answer to t1 is %v; want its result, then the steer", last)
	}
	if got := h.payloads(proto.EvUserSteer); len(got) != 1 {
		t.Fatalf("%d user.steer events", len(got))
	}
	if left := h.sess.TakeSteers(); len(left) != 0 {
		t.Fatalf("delivered steering left in the queue: %q", left)
	}
	h.checkRebuild(t)
}

// TestASteerTheTurnDidNotReachStaysWithTheCaller: a turn that ends with no tool call has no boundary to deliver steering
// at; it is not recorded, and TakeSteers returns it for the caller to queue as a follow-up.
func TestASteerTheTurnDidNotReachStaysWithTheCaller(t *testing.T) {
	h := newHarness(t, Budget{}, goinfertest.Says("done already"))
	if stop, err := steeredTurn(t, h, "hi", "also check the README"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("stop %q, %v", stop, err)
	}
	if got := h.payloads(proto.EvUserSteer); len(got) != 0 {
		t.Fatalf("recorded %v", got)
	}
	if left := h.sess.TakeSteers(); len(left) != 1 || left[0] != "also check the README" {
		t.Fatalf("left %q", left)
	}
	h.checkRebuild(t)
}

// TestASteeredSessionAlwaysReopens: whatever the log holds between the answer's last tool result and the user.steer (a
// checkpoint, a note, a compaction that masks that very result), the session rebuilds, with the steer after the results
// in the answer and the mask applied.
func TestASteeredSessionAlwaysReopens(t *testing.T) {
	h := newHarness(t, Budget{},
		goinfertest.Calls("", "t1", "grep", `{"pattern":"func applyTokenBudget"}`),
		goinfertest.Says("ok"))
	if stop, err := steeredTurn(t, h, "Where is applyTokenBudget?", "look at the tests instead"); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("stop %q, %v", stop, err)
	}
	evs, err := h.st.Events("s_test", 0)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(evs, func(ev proto.Event) bool { return ev.Type == proto.EvUserSteer })
	if i < 0 {
		t.Fatal("no user.steer recorded")
	}
	// Its cause is the turn's user.message (proto.UserSteer), not the tool result it follows.
	if u := slices.IndexFunc(evs, func(ev proto.Event) bool { return ev.Type == proto.EvUserMessage }); u < 0 || evs[i].Cause != evs[u].Seq {
		t.Fatalf("user.steer's cause %d; want the turn's user.message (%v)", evs[i].Cause, u)
	}
	mk := func(typ proto.EventType, p any) proto.Event {
		e, err := proto.NewEvent(evs[i].Seq, time.Now(), typ, 0, p)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	gap := []proto.Event{
		mk(proto.EvCheckpoint, proto.Checkpoint{ID: "t1", Workspace: h.ws.Root(), Unavailable: "test"}),
		mk(proto.EvError, proto.ErrorEvent{Class: NoticeClass, Message: "a note"}),
		mk(proto.EvCompaction, proto.Compaction{Trigger: "test", Masked: []proto.MaskedResult{{ID: "t1", Stub: "[masked]"}}}),
	}
	spliced := slices.Concat(evs[:i], gap, evs[i:])
	conv, err := Rebuild(spliced, h.ws.Root(), *h.sess.Conversation())
	if err != nil {
		t.Fatalf("the session does not reopen: %v", err)
	}
	var answer []server.Block
	for _, m := range conv.Messages() {
		if slices.ContainsFunc(m.Content, func(b server.Block) bool { return b.Type == "tool_result" }) {
			answer = m.Content
		}
	}
	if len(answer) != 2 || answer[0].Result != "[masked]" || answer[1].Text != "look at the tests instead" {
		t.Fatalf("the answer rebuilt: %+v", answer)
	}
}

// TestASteerInAStepThatEndsTheTurnIsNotDelivered: steering is joined to the answer only as the next request goes out. A
// step whose answer is the turn's last (here the request budget trips before another request) records no user.steer,
// and the steering stays with the caller, who queues it as a follow-up.
func TestASteerInAStepThatEndsTheTurnIsNotDelivered(t *testing.T) {
	b := testBudget
	b.MaxRequests = 1
	h := newHarness(t, b, goinfertest.Calls("", "t1", "grep", `{"pattern":"x"}`))
	if stop, err := steeredTurn(t, h, "hi", "too late"); err != nil || stop != proto.StopBudget {
		t.Fatalf("stop %q, %v", stop, err)
	}
	if got := h.payloads(proto.EvUserSteer); len(got) != 0 {
		t.Fatalf("recorded as steered though no request carried it: %v", got)
	}
	if left := h.sess.TakeSteers(); len(left) != 1 || left[0] != "too late" {
		t.Fatalf("left %q", left)
	}
	h.checkRebuild(t)
}

// TestASteerThatOverfillsTheWindowEndsTheTurnCleanly: steering is counted in the request's size before the window
// check, so a steer too long for the window ends the turn window_full, as tack ends any request the window cannot
// take, instead of failing at the server; it is not recorded as steered, the request is not sent, and the steering
// stays with the caller, who queues it as a follow-up.
func TestASteerThatOverfillsTheWindowEndsTheTurnCleanly(t *testing.T) {
	h := newHarness(t, Budget{}, goinfertest.Calls("", "t1", "grep", `{"pattern":"x"}`), goinfertest.Says("never sent"))
	// count_tokens, asked once the estimate passes 90% of the window, says the request does not fit.
	h.script.Tokens = 1 << 20
	// About 48 KB: over 16,384 tokens at 2 bytes a token.
	long := strings.Repeat("read every file in the repository first; ", 1200)
	stop, err := steeredTurn(t, h, "hi", long)
	if err != nil || stop != proto.StopWindowFull {
		t.Fatalf("stop %q, %v; want window_full", stop, err)
	}
	if len(h.script.Requests) != 1 || len(h.payloads(proto.EvUserSteer)) != 0 {
		t.Fatalf("%d requests sent, %d user.steer; want 1 and none", len(h.script.Requests), len(h.payloads(proto.EvUserSteer)))
	}
	if left := h.sess.TakeSteers(); len(left) != 1 || left[0] != long {
		t.Fatalf("the steer was not handed back: %d left", len(left))
	}
	h.checkRebuild(t)
}

// steeredTurn starts a turn with text, steers it with steer before it runs (each turn has its own steering queue, made
// by Start), and runs it.
func steeredTurn(t *testing.T, h *harness, text, steer string) (string, error) {
	t.Helper()
	if _, err := h.sess.Start(text); err != nil {
		return proto.StopError, err
	}
	h.sess.Steer(steer)
	return h.sess.Run(context.Background())
}

// TestATurnsSteeringNeverReachesTheNext: each turn runs on the steering queue its caller gave it (UseSteers). Steering
// added to a turn's queue after that turn has ended (as a late client call, or a turn.end landing between a take and a
// put-back, would leave it) stays in that queue; the next turn, given its own, records no user.steer.
func TestATurnsSteeringNeverReachesTheNext(t *testing.T) {
	h := newHarness(t, Budget{}, goinfertest.Says("one"),
		goinfertest.Calls("", "t1", "grep", `{"pattern":"x"}`), goinfertest.Says("two"))
	first := &SteerQueue{}
	h.sess.UseSteers(first)
	if _, err := h.sess.Start("first"); err != nil {
		t.Fatal(err)
	}
	if stop, err := h.sess.Run(context.Background()); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("first: %q, %v", stop, err)
	}
	first.Add("meant for the first turn")
	h.sess.UseSteers(&SteerQueue{})
	if _, err := h.sess.Start("second"); err != nil {
		t.Fatal(err)
	}
	if h.sess.Steers() == first {
		t.Fatal("the second turn shares the first turn's queue")
	}
	if stop, err := h.sess.Run(context.Background()); err != nil || stop != proto.StopEndTurn {
		t.Fatalf("second: %q, %v", stop, err)
	}
	if got := h.payloads(proto.EvUserSteer); len(got) != 0 {
		t.Fatalf("the first turn's steering reached the second: %v", got)
	}
	if left := first.Take(); len(left) != 1 {
		t.Fatalf("the first turn's queue: %q", left)
	}
}
