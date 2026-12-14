package core

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/trace"
)

func TestTraceGetReturnsDerivedSpanTree(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sid := proto.SessionID("s_01JATRACE00000000000000000")
	l, err := st.Create(sid)
	if err != nil {
		t.Fatal(err)
	}
	reused := 400
	if _, err := l.Append(proto.EvSessionCreated, 0, proto.SessionCreated{Workspace: "/repo", Model: "m", Mode: proto.ModeAsk}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(proto.EvUserMessage, 0, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("say hello")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(proto.EvRequestSent, 0, proto.RequestSent{Request: 1, Server: "local", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(proto.EvUsage, 0, proto.Usage{Request: 1, Server: "local", Prompt: 600, Reused: &reused, Output: 20, WallMS: 180}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(proto.EvTurnEnd, 0, proto.TurnEnd{StopReason: proto.StopEndTurn}); err != nil {
		t.Fatal(err)
	}
	l.Close()

	ts := httptest.NewServer(stuckModel())
	t.Cleanup(ts.Close)
	_, cl, _ := daemonOn(t, st, ts.URL)

	var got proto.TraceGetResult
	if err := cl.Call(proto.MethodTraceGet, proto.TraceGetParams{Session: sid}, &got); err != nil {
		t.Fatalf("trace/get: %v", err)
	}
	var tr trace.Trace
	if err := json.Unmarshal(got.Trace, &tr); err != nil {
		t.Fatalf("unmarshal trace: %v (%s)", err, got.Trace)
	}
	if tr.Session != sid || len(tr.Turns) != 1 || len(tr.Turns[0].Requests) != 1 || tr.Turns[0].Requests[0].Prompt != 600 {
		t.Fatalf("unexpected trace: %+v", tr)
	}

	// Unknown session returns CodeUnknownSession.
	var pe *proto.Error
	if err := cl.Call(proto.MethodTraceGet, proto.TraceGetParams{Session: "s_01JAMISSING000000000000000"}, nil); !errors.As(err, &pe) || pe.Code != proto.CodeUnknownSession {
		t.Fatalf("missing session trace/get: got %v, want CodeUnknownSession", err)
	}
}
