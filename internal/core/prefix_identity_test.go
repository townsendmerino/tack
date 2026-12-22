package core

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/perms"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/sandbox"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/store"
)

// wireEnvelope decodes the top-level fields of a /v1/messages JSON body as raw bytes so prefix checks compare exact
// wire bytes (DESIGN §7.2) rather than re-marshaled Go values.
type wireEnvelope struct {
	Model       json.RawMessage   `json:"model"`
	MaxTokens   json.RawMessage   `json:"max_tokens"`
	System      json.RawMessage   `json:"system"`
	Tools       json.RawMessage   `json:"tools"`
	Thinking    json.RawMessage   `json:"thinking"`
	Temperature json.RawMessage   `json:"temperature"`
	TopP        json.RawMessage   `json:"top_p"`
	TopK        json.RawMessage   `json:"top_k"`
	ToolChoice  json.RawMessage   `json:"tool_choice"`
	Messages    []json.RawMessage `json:"messages"`
}

// wireMessageBlocks decodes a raw wire message's role and content blocks as raw JSON slices.
type wireMessageBlocks struct {
	Role    string            `json:"role"`
	Content []json.RawMessage `json:"content"`
}

// wireRecorder wraps a goinfertest.Scripted handler to record every raw POST /v1/messages body byte-for-byte, and can
// optionally stall one request (blockAt, 1-based) until the client cancels its context.
type wireRecorder struct {
	script *goinfertest.Scripted

	mu       sync.Mutex
	bodies   [][]byte
	blockAt  int           // 1-based /v1/messages request number to hold until context cancel; 0 disables
	blocked  chan struct{} // closed once the stalled request has arrived and been recorded
	released chan struct{} // closed once the stalled request exits
}

func newWireRecorder(script *goinfertest.Scripted) *wireRecorder {
	return &wireRecorder{script: script}
}

func (wr *wireRecorder) stallOn(n int) (arrived, exited <-chan struct{}) {
	wr.mu.Lock()
	defer wr.mu.Unlock()
	wr.blockAt = n
	wr.blocked = make(chan struct{})
	wr.released = make(chan struct{})
	return wr.blocked, wr.released
}

func (wr *wireRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/messages" {
		wr.script.ServeHTTP(w, r)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	wr.mu.Lock()
	wr.bodies = append(wr.bodies, raw)
	n := len(wr.bodies)
	block := wr.blockAt == n
	blocked, released := wr.blocked, wr.released
	wr.mu.Unlock()

	if block {
		close(blocked)
		<-r.Context().Done()
		close(released)
		return
	}
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(raw))
	wr.script.ServeHTTP(w, r2)
}

func (wr *wireRecorder) body(t *testing.T, idx int) []byte {
	t.Helper()
	wr.mu.Lock()
	defer wr.mu.Unlock()
	if idx < 0 || idx >= len(wr.bodies) {
		t.Fatalf("recorded %d /v1/messages requests; wanted index %d", len(wr.bodies), idx)
	}
	return bytes.Clone(wr.bodies[idx])
}

func decodeEnvelope(t *testing.T, label string, raw []byte) wireEnvelope {
	t.Helper()
	var env wireEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("%s: unmarshal wire request: %v", label, err)
	}
	return env
}

// assertWirePrefixEqual checks that got matches want byte-for-byte across the stable prefix (model, max_tokens, system,
// tools, thinking, sampling, tool_choice) and the first sharedMsgs messages.
func assertWirePrefixEqual(t *testing.T, label string, wantRaw, gotRaw []byte, sharedMsgs int) {
	t.Helper()
	want := decodeEnvelope(t, label+" (want)", wantRaw)
	got := decodeEnvelope(t, label+" (got)", gotRaw)
	fields := []struct {
		name      string
		want, got json.RawMessage
	}{
		{"model", want.Model, got.Model},
		{"max_tokens", want.MaxTokens, got.MaxTokens},
		{"system", want.System, got.System},
		{"tools", want.Tools, got.Tools},
		{"thinking", want.Thinking, got.Thinking},
		{"temperature", want.Temperature, got.Temperature},
		{"top_p", want.TopP, got.TopP},
		{"top_k", want.TopK, got.TopK},
		{"tool_choice", want.ToolChoice, got.ToolChoice},
	}
	for _, f := range fields {
		if !bytes.Equal(f.want, f.got) {
			t.Errorf("%s: wire field %s drifted:\nwant %s\n got %s", label, f.name, f.want, f.got)
		}
	}
	if len(want.Messages) < sharedMsgs || len(got.Messages) < sharedMsgs {
		t.Fatalf("%s: message counts want=%d got=%d; need at least %d", label, len(want.Messages), len(got.Messages), sharedMsgs)
	}
	for i := range sharedMsgs {
		if !bytes.Equal(want.Messages[i], got.Messages[i]) {
			t.Errorf("%s: messages[%d] drifted:\nwant %s\n got %s", label, i, want.Messages[i], got.Messages[i])
		}
	}
}

func waitSessionTurnEnd(t *testing.T, events chan proto.Event) []proto.Event {
	t.Helper()
	return untilTurnEnd(t, events)
}

func waitDaemonIdle(t *testing.T, c *Core, id proto.SessionID) {
	t.Helper()
	s, perr := c.session(id)
	if perr != nil {
		t.Fatal(perr)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		busy := s.running || s.ending != 0
		s.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session %s still busy after 5s", id)
		}
	}
}

// TestPrefixWireBytesAcrossForkAndRewind locks down the wire-level prefix identity invariant (DESIGN §7.2) across
// session/fork and rewind (EvRewind + fork, and continuing the rewound parent on a fresh daemon), including section-
// loaded instructions replayed from the log.
func TestPrefixWireBytesAcrossForkAndRewind(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script := goinfertest.NewScripted("m", 16384,
		goinfertest.Calls("", "r1", "read", `{"path":"a.go"}`), // req 0: parent turn 1, step 1
		goinfertest.Says("read a.go"),                          // req 1: parent turn 1, step 2
		goinfertest.Says("parent turn two reply"),              // req 2: parent turn 2
		goinfertest.Says("forked reply"),                       // req 3: session/fork child
		goinfertest.Says("rewind fork reply"),                  // req 4: rewind fork child on daemon 2
		goinfertest.Says("rewound parent reply"),               // req 5: parent after EvRewind on daemon 2
	)
	rec := newWireRecorder(script)
	ts := httptest.NewServer(rec)
	t.Cleanup(ts.Close)

	secOpt := func(o *Options) { o.SectionInstructions = true }
	d1, cl1, evs1 := daemonOn(t, st, ts.URL, secOpt)

	ws := repo(t)
	claudeMD := "# Repo\n\nIntro line.\n\n## Reading\n<!-- tack:on read:a.go -->\nAlways cite path:line.\n\n## Filler\n\n" +
		strings.Repeat("a line of filler text to push the file over its whole-file budget\n", 300)
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte(claudeMD), 0o644); err != nil {
		t.Fatal(err)
	}

	var parent proto.SessionNewResult
	if err := cl1.Call(proto.MethodSessionNew, proto.SessionNewParams{Workspace: ws, Model: "main", Mode: proto.ModePlan}, &parent); err != nil {
		t.Fatal(err)
	}
	if err := cl1.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: parent.Session}, nil); err != nil {
		t.Fatal(err)
	}
	if err := cl1.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
		Session: parent.Session, Content: []proto.ContentBlock{proto.Text("inspect a.go")},
	}, nil); err != nil {
		t.Fatal(err)
	}
	turn1 := waitSessionTurnEnd(t, evs1)
	end1 := turn1[len(turn1)-1].Seq
	waitDaemonIdle(t, d1, parent.Session)

	// Turn 2 on parent establishes the baseline wire prefix for everything through Turn 1 ([U1, A1, TR1, A2]).
	if err := cl1.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
		Session: parent.Session, Content: []proto.ContentBlock{proto.Text("parent turn two")},
	}, nil); err != nil {
		t.Fatal(err)
	}
	waitSessionTurnEnd(t, evs1)
	waitDaemonIdle(t, d1, parent.Session)

	// Fork at end1 via session/fork and prompt the child on the same daemon.
	var forked proto.SessionForkResult
	if err := cl1.Call(proto.MethodSessionFork, proto.SessionForkParams{Session: parent.Session, AtSeq: end1}, &forked); err != nil {
		t.Fatalf("session/fork: %v", err)
	}
	if err := cl1.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: forked.Session}, nil); err != nil {
		t.Fatal(err)
	}
	waitSessionTurnEnd(t, evs1) // replay of Turn 1 up to end1
	if err := cl1.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
		Session: forked.Session, Content: []proto.ContentBlock{proto.Text("forked branch")},
	}, nil); err != nil {
		t.Fatal(err)
	}
	waitSessionTurnEnd(t, evs1)
	waitDaemonIdle(t, d1, forked.Session)

	if err := d1.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate tack rewind: append EvRewind to parent's log and fork at end1 (forkBoundary).
	rwLog, err := st.OpenLog(parent.Session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rwLog.Append(proto.EvRewind, end1, proto.Rewind{To: end1, Workspace: ws}); err != nil {
		t.Fatal(err)
	}
	if err := rwLog.Close(); err != nil {
		t.Fatal(err)
	}
	rewindChild := store.NewSessionID(time.Now().Add(time.Second))
	if err := loop.Fork(st, parent.Session, rewindChild, end1); err != nil {
		t.Fatalf("rewind fork: %v", err)
	}

	// Reopen both the rewind fork and the rewound parent on a fresh daemon.
	d2, cl2, evs2 := daemonOn(t, st, ts.URL, secOpt)
	if err := cl2.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: rewindChild}, nil); err != nil {
		t.Fatal(err)
	}
	waitSessionTurnEnd(t, evs2) // replay up to end1
	if err := cl2.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
		Session: rewindChild, Content: []proto.ContentBlock{proto.Text("after rewind fork")},
	}, nil); err != nil {
		t.Fatal(err)
	}
	waitSessionTurnEnd(t, evs2)
	waitDaemonIdle(t, d2, rewindChild)

	if err := cl2.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: parent.Session}, nil); err != nil {
		t.Fatal(err)
	}
	waitSessionTurnEnd(t, evs2) // replay Turn 1
	waitSessionTurnEnd(t, evs2) // replay Turn 2 (EvRewind follows after Turn 2's turn.end)
	if err := cl2.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
		Session: parent.Session, Content: []proto.ContentBlock{proto.Text("after rewind parent")},
	}, nil); err != nil {
		t.Fatal(err)
	}
	waitSessionTurnEnd(t, evs2)

	parentTurn2 := rec.body(t, 2) // [U1, A1, TR1(+section), A2, U2]
	forkedReq := rec.body(t, 3)   // [U1, A1, TR1(+section), A2, U_forked]
	rewindFork := rec.body(t, 4)  // [U1, A1, TR1(+section), A2, U_rewind_fork]
	rewindPar := rec.body(t, 5)   // [U1, A1, TR1(+section), A2, U2, A3, U_rewind_parent]

	assertWirePrefixEqual(t, "session/fork vs parent turn 2", parentTurn2, forkedReq, 4)
	assertWirePrefixEqual(t, "rewind fork vs parent turn 2", parentTurn2, rewindFork, 4)
	assertWirePrefixEqual(t, "rewound parent vs parent turn 2", parentTurn2, rewindPar, 5)

	// Confirm the tail actually diverged on the forks so the prefix check is non-trivial.
	pEnv := decodeEnvelope(t, "parent turn 2", parentTurn2)
	fEnv := decodeEnvelope(t, "forked", forkedReq)
	rfEnv := decodeEnvelope(t, "rewind fork", rewindFork)
	if bytes.Equal(pEnv.Messages[4], fEnv.Messages[4]) || bytes.Equal(pEnv.Messages[4], rfEnv.Messages[4]) {
		t.Fatalf("expected fork tail message to differ from parent turn 2")
	}
	// Confirm the tool result in the shared prefix actually carried the loaded CLAUDE.md section.
	if !bytes.Contains(pEnv.Messages[2], []byte("Always cite path:line.")) {
		t.Fatalf("messages[2] did not carry the CLAUDE.md section note; test did not exercise section replay: %s", pEnv.Messages[2])
	}
}

// TestPrefixWireBytesAcrossMidTurnCancel verifies that cancelling a turn mid-stream or while a permission prompt waits
// preserves the exact wire prefix of all prior messages on the next prompt (and on a fork cut before the cancelled
// turn).
func TestPrefixWireBytesAcrossMidTurnCancel(t *testing.T) {
	t.Run("mid-stream cancel", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		script := goinfertest.NewScripted("m", 16384,
			goinfertest.Says("first reply"),        // req 0: turn 1
			goinfertest.Says("after cancel reply"), // req 2: turn 3 (req 1 stalls and is cancelled)
		)
		rec := newWireRecorder(script)
		arrived, exited := rec.stallOn(2) // 1-based: 2nd /v1/messages request (index 1)
		ts := httptest.NewServer(rec)
		t.Cleanup(ts.Close)

		d, cl, evs := daemonOn(t, st, ts.URL)
		ws := repo(t)
		var sess proto.SessionNewResult
		if err := cl.Call(proto.MethodSessionNew, proto.SessionNewParams{Workspace: ws, Model: "main", Mode: proto.ModePlan}, &sess); err != nil {
			t.Fatal(err)
		}
		if err := cl.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sess.Session}, nil); err != nil {
			t.Fatal(err)
		}
		if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: sess.Session, Content: []proto.ContentBlock{proto.Text("turn one")},
		}, nil); err != nil {
			t.Fatal(err)
		}
		waitSessionTurnEnd(t, evs)
		waitDaemonIdle(t, d, sess.Session)

		// Turn 2 stalls mid-stream; cancel it with session/cancel.
		if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: sess.Session, Content: []proto.ContentBlock{proto.Text("turn two cancelled")},
		}, nil); err != nil {
			t.Fatal(err)
		}
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("stalled stream request never arrived")
		}
		if err := cl.Call(proto.MethodSessionCancel, proto.SessionCancelParams(sess), nil); err != nil {
			t.Fatalf("session/cancel: %v", err)
		}
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Fatal("cancelled stream handler never exited")
		}
		cancelledEvs := waitSessionTurnEnd(t, evs)
		if v, _ := cancelledEvs[len(cancelledEvs)-1].Decode(); v.(proto.TurnEnd).StopReason != proto.StopCancelled {
			t.Fatalf("turn 2 ended %+v; want cancelled", v)
		}
		waitDaemonIdle(t, d, sess.Session)

		// Turn 3 continues after the cancel.
		if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: sess.Session, Content: []proto.ContentBlock{proto.Text("turn three recovery")},
		}, nil); err != nil {
			t.Fatal(err)
		}
		waitSessionTurnEnd(t, evs)

		reqCancelled := rec.body(t, 1) // [U1, A1, U2]
		reqRecovered := rec.body(t, 2) // [U1, A1, U2+U3]

		// Everything before the cancelled turn ([U1, A1]) is byte-identical.
		assertWirePrefixEqual(t, "post-stream-cancel vs cancelled request", reqCancelled, reqRecovered, 2)

		// And the cancelled user message block itself stays byte-identical as block 0 of messages[2].
		var mWant, mGot wireMessageBlocks
		if err := json.Unmarshal(decodeEnvelope(t, "cancelled", reqCancelled).Messages[2], &mWant); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(decodeEnvelope(t, "recovered", reqRecovered).Messages[2], &mGot); err != nil {
			t.Fatal(err)
		}
		if len(mWant.Content) != 1 || len(mGot.Content) != 2 || !bytes.Equal(mWant.Content[0], mGot.Content[0]) {
			t.Fatalf("tail user message after stream cancel drifted:\nwant %+v\n got %+v", mWant.Content, mGot.Content)
		}
	})

	t.Run("mid-permission cancel and pre-cancel fork", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		script := goinfertest.NewScripted("m", 16384,
			goinfertest.Calls("", "r1", "read", `{"path":"a.go"}`),                        // req 0: turn 1 step 1
			goinfertest.Says("read a.go"),                                                 // req 1: turn 1 step 2
			goinfertest.Calls("", "w1", "write", `{"path":"AGENTS.md","content":"hi\n"}`), // req 2: turn 2 asks permission
			goinfertest.Says("recovered after perm cancel"),                               // req 3: turn 3 after cancel
			goinfertest.Says("forked before cancel"),                                      // req 4: fork at end1
		)
		rec := newWireRecorder(script)
		ts := httptest.NewServer(rec)
		t.Cleanup(ts.Close)

		editOpt := func(o *Options) {
			o.Edit = func(root string, _ sandbox.Target) (EditKit, error) {
				return EditKit{Shell: noShell{}, Engine: &perms.Engine{Root: root, Sandboxed: true}}, nil
			}
		}
		d, cl, evs := daemonOn(t, st, ts.URL, editOpt)
		ws := gitWorkspace(t, "")
		if err := os.WriteFile(filepath.Join(ws, "a.go"), []byte("package a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var sess proto.SessionNewResult
		if err := cl.Call(proto.MethodSessionNew, proto.SessionNewParams{
			Workspace: ws, Model: "main", Mode: proto.ModeAuto, Confirmed: true,
		}, &sess); err != nil {
			t.Fatal(err)
		}
		if err := cl.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: sess.Session}, nil); err != nil {
			t.Fatal(err)
		}
		if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: sess.Session, Content: []proto.ContentBlock{proto.Text("inspect a.go")},
		}, nil); err != nil {
			t.Fatal(err)
		}
		turn1 := waitSessionTurnEnd(t, evs)
		end1 := turn1[len(turn1)-1].Seq
		waitDaemonIdle(t, d, sess.Session)

		// Turn 2 blocks on permission/respond for AGENTS.md; cancel it with session/cancel.
		if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: sess.Session, Content: []proto.ContentBlock{proto.Text("update AGENTS.md")},
		}, nil); err != nil {
			t.Fatal(err)
		}
		await(t, evs, proto.EvPermissionRequested)
		if err := cl.Call(proto.MethodSessionCancel, proto.SessionCancelParams(sess), nil); err != nil {
			t.Fatalf("session/cancel: %v", err)
		}
		cancelledEvs := waitSessionTurnEnd(t, evs)
		if v, _ := cancelledEvs[len(cancelledEvs)-1].Decode(); v.(proto.TurnEnd).StopReason != proto.StopCancelled {
			t.Fatalf("turn 2 ended %+v; want cancelled", v)
		}
		waitDaemonIdle(t, d, sess.Session)

		// Turn 3 continues after the cancelled permission prompt.
		if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: sess.Session, Content: []proto.ContentBlock{proto.Text("skip AGENTS.md instead")},
		}, nil); err != nil {
			t.Fatal(err)
		}
		waitSessionTurnEnd(t, evs)
		waitDaemonIdle(t, d, sess.Session)

		// Fork at end1 (before the cancelled turn) to verify discarding a cancelled turn via fork keeps exact prefix.
		var forked proto.SessionForkResult
		if err := cl.Call(proto.MethodSessionFork, proto.SessionForkParams{Session: sess.Session, AtSeq: end1}, &forked); err != nil {
			t.Fatalf("session/fork: %v", err)
		}
		if err := cl.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: forked.Session}, nil); err != nil {
			t.Fatal(err)
		}
		waitSessionTurnEnd(t, evs) // replay up to end1
		if err := cl.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: forked.Session, Content: []proto.ContentBlock{proto.Text("try another approach")},
		}, nil); err != nil {
			t.Fatal(err)
		}
		waitSessionTurnEnd(t, evs)

		reqTurn2 := rec.body(t, 2)           // [U1, A1, TR1, A2, U2]
		reqAfterPermCancel := rec.body(t, 3) // [U1, A1, TR1, A2, U2, A3(w1), TR2(denied)+U3]
		reqForked := rec.body(t, 4)          // [U1, A1, TR1, A2, U_forked]

		assertWirePrefixEqual(t, "post-permission-cancel vs turn 2", reqTurn2, reqAfterPermCancel, 5)
		assertWirePrefixEqual(t, "pre-cancel fork vs turn 2", reqTurn2, reqForked, 4)
	})
}
