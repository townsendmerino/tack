package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/trace"
)

// TestTraceCommand: tack trace prints the text waterfall and -json prints the derived span tree; invalid session ids
// and missing sessions fail cleanly.
func TestTraceCommand(t *testing.T) {
	cfg := writeConfig(t, "http://127.0.0.1:1")
	_, _, stateDir, err := daemonConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewSessionID(time.Now())
	l, err := st.Create(id)
	if err != nil {
		t.Fatal(err)
	}
	reused := 100
	prefilled := 200
	_, _ = l.Append(proto.EvSessionCreated, 0, proto.SessionCreated{Workspace: "/repo", Model: "qwen3-8b", Mode: proto.ModePlan})
	_, _ = l.Append(proto.EvUserMessage, 0, proto.UserMessage{Content: []proto.ContentBlock{proto.Text("check trace")}})
	_, _ = l.Append(proto.EvRequestSent, 0, proto.RequestSent{Request: 1})
	_, _ = l.Append(proto.EvUsage, 0, proto.Usage{Request: 1, Server: "local", Prompt: 300, Reused: &reused, Prefilled: &prefilled, Output: 25, WallMS: 180})
	_, _ = l.Append(proto.EvTurnEnd, 0, proto.TurnEnd{StopReason: proto.StopEndTurn})
	_ = l.Close()

	// Text waterfall.
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"trace", "-config", cfg, string(id)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("trace: exit %d, stderr=%s", code, stderr.String())
	}
	for _, want := range []string{"session " + string(id), `"check trace"`, "prompt 300 (reused 100, prefill 200)", "180ms"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("waterfall missing %q:\n%s", want, stdout.String())
		}
	}

	// JSON output decodes cleanly to trace.Trace.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"trace", "-json", "-config", cfg, string(id)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("trace -json: exit %d, stderr=%s", code, stderr.String())
	}
	var tr trace.Trace
	if err := json.Unmarshal(stdout.Bytes(), &tr); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, stdout.String())
	}
	if tr.Session != id || len(tr.Turns) != 1 || len(tr.Turns[0].Requests) != 1 || tr.Turns[0].Requests[0].WallMS != 180 {
		t.Fatalf("unexpected trace json: %+v", tr)
	}

	// HTML output to stdout ("-").
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"trace", "-html", "-", "-config", cfg, string(id)}, &stdout, &stderr); code != exitOK {
		t.Fatalf("trace -html -: exit %d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "<!doctype html>") || !strings.Contains(stdout.String(), string(id)) {
		t.Fatalf("unexpected html output:\n%s", stdout.String())
	}

	// Bad id -> usage error.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"trace", "bad-id"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("bad id: exit %d, want %d", code, exitUsage)
	}
}
