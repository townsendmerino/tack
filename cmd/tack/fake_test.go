package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/proto"
)

// TestFakeDaemonReplaysFixtureAndAnswersPrompt: tack daemon --fake seeds a store from a recorded events.jsonl fixture,
// serves the real daemon protocol (session/list, session/subscribe replay, session/prompt through the deterministic
// fake model source), and shuts down cleanly on daemon/shutdown.
func TestFakeDaemonReplaysFixtureAndAnswersPrompt(t *testing.T) {
	// Create a fixture log by seeding a temporary source store.
	srcState := t.TempDir()
	ws := t.TempDir()
	srcID := seedTestSession(t, srcState, ws, "What does main do?", "It starts the app.")
	fixturePath := filepath.Join(srcState, "sessions", string(srcID), "events.jsonl")

	// Short state dir under /tmp so the Unix domain socket fits macOS's path limit.
	stateDir, err := os.MkdirTemp("/tmp", "tkfaketest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(stateDir) })

	ids, err := seedFakeStore(stateDir, fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != srcID {
		t.Fatalf("seeded ids = %v, want [%s]", ids, srcID)
	}

	ctx := t.Context()
	var errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runFakeDaemon(ctx, stateDir, &errBuf)
	}()

	var c *daemon.Conn
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if c, err = daemon.Dial(stateDir, cliClient, nil, 0); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fake daemon never served: %v\nlog: %s", err, errBuf.String())
		}
	}
	defer c.Close()

	// 1. session/list returns the seeded session.
	var listed proto.SessionListResult
	if err := c.Call(proto.MethodSessionList, proto.SessionListParams{}, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Sessions) != 1 || listed.Sessions[0].ID != srcID {
		t.Fatalf("session/list = %+v, want [%s]", listed.Sessions, srcID)
	}

	// 2. session/subscribe replays the fixture events, then a new prompt gets a deterministic fake reply.
	var (
		mu       sync.Mutex
		gotEvs   []proto.Event
		turnEnds int
		replied  = make(chan struct{}, 1)
	)
	c.OnEvent = func(p proto.SessionEventParams) {
		mu.Lock()
		defer mu.Unlock()
		gotEvs = append(gotEvs, p.Event)
		if p.Event.Type == proto.EvTurnEnd {
			turnEnds++
			if turnEnds == 2 {
				select {
				case replied <- struct{}{}:
				default:
				}
			}
		}
	}
	if err := c.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: srcID}, nil); err != nil {
		t.Fatal(err)
	}

	// Send a follow-up prompt; the fake model source should answer without any real model server.
	if err := c.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
		Session: srcID,
		Content: []proto.ContentBlock{proto.Text("hello fake")},
	}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-replied:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for fake reply; got %d events", len(gotEvs))
	}

	mu.Lock()
	var sawReply bool
	for _, ev := range gotEvs {
		if ev.Type == proto.EvAssistantMessage {
			if v, err := ev.Decode(); err == nil {
				for _, b := range v.(proto.AssistantMessage).Content {
					if strings.Contains(b.Text, "fake daemon: received hello fake") {
						sawReply = true
					}
				}
			}
		}
	}
	mu.Unlock()
	if !sawReply {
		for _, ev := range gotEvs {
			t.Logf("event seq=%d type=%s payload=%s", ev.Seq, ev.Type, string(ev.Payload))
		}
		t.Fatal("did not receive deterministic fake daemon reply")
	}

	// Clean shutdown via daemon/shutdown.
	if err := c.Call(proto.MethodDaemonShutdown, proto.DaemonShutdownParams{}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != exitOK {
			t.Fatalf("fake daemon exited %d: %s", code, errBuf.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("fake daemon did not exit after shutdown")
	}
}

// TestFakeDaemonRejectsBadFixtures: missing, empty, or malformed fixtures fail loudly before serving.
func TestFakeDaemonRejectsBadFixtures(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.jsonl")
	bad := filepath.Join(dir, "bad.jsonl")
	wrongFirst := filepath.Join(dir, "wrong.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("{not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrongFirst, []byte(`{"seq":1,"type":"turn.end","payload":{}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"missing path", []string{"daemon", "--fake", filepath.Join(dir, "nope.jsonl")}, exitError},
		{"empty file", []string{"daemon", "--fake", empty}, exitError},
		{"bad json", []string{"daemon", "--fake", bad}, exitError},
		{"wrong first event", []string{"daemon", "--fake", wrongFirst}, exitError},
	} {
		var stdout, stderr bytes.Buffer
		if code := dispatch(tc.args, &stdout, &stderr); code != tc.want {
			t.Errorf("%s: exit %d, want %d (stderr=%q)", tc.name, code, tc.want, stderr.String())
		}
	}
}
