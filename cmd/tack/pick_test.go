package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/store"
)

// TestThePickerOverTheDaemon: a workspace with no prompted session has no picker, and looking makes no session; one with
// an earlier session offers it by its title; opening one left in auto moves it to ask, and one in another mode keeps it;
// opening a new one makes it in the opener's mode.
func TestThePickerOverTheDaemon(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("auto mode needs the macOS sandbox")
	}
	ts := httptest.NewServer(goinfertest.NewScripted("m", 16384))
	defer ts.Close()
	dir, err := os.MkdirTemp("/tmp", "tack-") // short: the socket's path must fit in 103 bytes
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	stateDir, cfg, ws := filepath.Join(dir, "s"), filepath.Join(dir, "config.toml"), t.TempDir()
	if err := os.WriteFile(cfg, []byte("state_dir = \""+stateDir+"\"\n[daemon]\nshutdown_grace = \"1s\"\n"+
		"[servers.local]\nkind = \"goinfer-remote\"\nurl = \""+ts.URL+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := make(chan int, 1)
	go func() { ran <- dispatch([]string{"daemon", "run", "-config", cfg}, &bytes.Buffer{}, &bytes.Buffer{}) }()
	var c *daemon.Conn
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if c, err = daemon.Dial(stateDir, tuiClient, nil, 0); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon never served: %v", err)
		}
	}
	defer func() {
		c.Call(proto.MethodDaemonShutdown, proto.DaemonShutdownParams{}, nil)
		c.Close()
		<-ran
	}()

	o := newOpener(c, ws, proto.ModePlan, nil, nil, nil)
	if p := o.picker(); p != nil {
		t.Fatalf("a picker with nothing to pick: %+v", p.Sessions)
	}
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	left := func(at time.Time, mode proto.Mode, title string) proto.SessionID {
		id := store.NewSessionID(at)
		l, err := st.Create(id)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		l.Append(proto.EvSessionCreated, 0, proto.SessionCreated{Workspace: ws, Model: "main", Mode: mode})
		u, err := l.Append(proto.EvUserMessage, 0, proto.UserMessage{Content: []proto.ContentBlock{proto.Text(title)}})
		if err != nil {
			t.Fatal(err)
		}
		l.Append(proto.EvTurnEnd, u.Seq, proto.TurnEnd{StopReason: proto.StopEndTurn})
		return id
	}
	auto, edits := left(time.Now(), proto.ModeAuto, "was auto"), left(time.Now().Add(time.Second), proto.ModeEdits, "was edits")
	p := o.picker()
	if p == nil || len(p.Sessions) != 2 || p.Sessions[0].Title != "was edits" || p.Sessions[1].Title != "was auto" {
		t.Fatalf("the picker: %+v", p)
	}
	modes := func() map[proto.SessionID]proto.Mode {
		all, err := o.sessions()
		if err != nil {
			t.Fatal(err)
		}
		m := map[proto.SessionID]proto.Mode{}
		for _, s := range all {
			m[s.ID] = s.Mode
		}
		return m
	}
	if m := modes(); len(m) != 2 || m[auto] != proto.ModeAuto {
		t.Fatalf("before any is opened: %v", m)
	}
	for _, id := range []proto.SessionID{auto, edits} {
		if _, err := p.Open(id); err != nil {
			t.Fatalf("open %s: %v", id, err)
		}
	}
	b, err := p.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if m := modes(); len(m) != 3 || m[auto] != proto.ModeAsk || m[edits] != proto.ModeEdits || m[b.(tuiBackend).sess] != proto.ModePlan {
		t.Errorf("after: %v; want auto's in ask, edits kept, the new one in plan", m)
	}
}

// TestPickSwitchIsolatesEventsAndClosesPreviousSubscription verifies that opener marks Current on Picker, skips
// duplicate subscriptions when re-opening the active session, redials and closes the previous connection on switch
// without triggering lost, and filters out cross-session events.
func TestPickSwitchIsolatesEventsAndClosesPreviousSubscription(t *testing.T) {
	ts := httptest.NewServer(goinfertest.NewScripted("m", 16384,
		goinfertest.Says("reply-s1-initial"),
		goinfertest.Says("reply-s2-initial"),
		goinfertest.Says("bleed-from-s1"),
		goinfertest.Says("live-from-s2"),
	))
	defer ts.Close()
	dir, err := os.MkdirTemp("/tmp", "tack-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	stateDir, cfg, ws := filepath.Join(dir, "s"), filepath.Join(dir, "config.toml"), t.TempDir()
	if err := os.WriteFile(cfg, []byte("state_dir = \""+stateDir+"\"\n[daemon]\nshutdown_grace = \"1s\"\n"+
		"[servers.local]\nkind = \"goinfer-remote\"\nurl = \""+ts.URL+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ran := make(chan int, 1)
	go func() { ran <- dispatch([]string{"daemon", "run", "-config", cfg}, &bytes.Buffer{}, &bytes.Buffer{}) }()
	dial := func() (*daemon.Conn, error) { return daemon.Dial(stateDir, tuiClient, nil, 0) }
	var firstConn *daemon.Conn
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if firstConn, err = dial(); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the daemon never served: %v", err)
		}
	}
	admin, err := dial()
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seen []proto.Event
	var lost atomic.Bool
	o := newOpener(firstConn, ws, proto.ModePlan, dial, func(ev proto.Event) {
		mu.Lock()
		seen = append(seen, ev)
		mu.Unlock()
	}, func() { lost.Store(true) })
	defer func() {
		admin.Call(proto.MethodDaemonShutdown, proto.DaemonShutdownParams{}, nil)
		admin.Close()
		<-ran
	}()

	// Create and prompt two sessions in plan mode so both work on Linux and darwin.
	makePrompted := func(promptText string) proto.SessionID {
		var r proto.SessionNewResult
		if err := admin.Call(proto.MethodSessionNew, proto.SessionNewParams{Workspace: ws, Model: "main", Mode: proto.ModePlan}, &r); err != nil {
			t.Fatal(err)
		}
		if err := admin.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
			Session: r.Session, Content: []proto.ContentBlock{proto.Text(promptText)},
		}, nil); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			var lr proto.SessionListResult
			if err := admin.Call(proto.MethodSessionList, proto.SessionListParams{Workspace: ws}, &lr); err == nil {
				for _, s := range lr.Sessions {
					if s.ID == r.Session && s.LastTurnAt != nil && s.Status == proto.StatusIdle {
						return r.Session
					}
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("turn on %s did not finish", r.Session)
			}
		}
	}
	s1 := makePrompted("first prompt")
	s2 := makePrompted("second prompt")

	// Open s1 via opener and flush any gated events.
	b1, err := o.open(s1)
	if err != nil {
		t.Fatalf("open s1: %v", err)
	}
	if r, ok := b1.(interface{ Ready() }); ok {
		r.Ready()
	}
	time.Sleep(50 * time.Millisecond)

	p := o.picker()
	if p == nil || p.Current != s1 {
		t.Fatalf("picker Current = %q, want %q", p.Current, s1)
	}

	// Re-opening s1 when already active must not replay duplicate events.
	mu.Lock()
	countAfterFirstOpen := len(seen)
	mu.Unlock()
	if _, err := o.open(s1); err != nil {
		t.Fatalf("re-open s1: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	countAfterReopen := len(seen)
	mu.Unlock()
	if countAfterReopen != countAfterFirstOpen {
		t.Fatalf("re-opening active session replayed events: got %d, want %d", countAfterReopen, countAfterFirstOpen)
	}

	// Switch to s2: previous connection closes without marking lost, and prompting s1 does not bleed into onEvent.
	mu.Lock()
	seen = nil
	mu.Unlock()
	b2, err := o.open(s2)
	if err != nil {
		t.Fatalf("open s2: %v", err)
	}
	if r, ok := b2.(interface{ Ready() }); ok {
		r.Ready()
	}
	select {
	case <-firstConn.Done():
	case <-time.After(time.Second):
		t.Fatal("switching sessions did not close previous connection")
	}
	if lost.Load() {
		t.Fatal("closing previous connection on session switch triggered onLost")
	}

	// Trigger a turn on s1 (inactive) and then on s2 (active).
	if err := admin.Call(proto.MethodSessionPrompt, proto.SessionPromptParams{
		Session: s1, Content: []proto.ContentBlock{proto.Text("background s1")},
	}, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	if err := b2.Prompt("foreground s2"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		var payloads []string
		for _, ev := range seen {
			payloads = append(payloads, string(ev.Payload))
		}
		joined := strings.Join(payloads, "\n")
		mu.Unlock()
		if strings.Contains(joined, "bleed-from-s1") || strings.Contains(joined, "background s1") {
			t.Fatalf("cross-session event bled into active session:\n%s", joined)
		}
		if strings.Contains(joined, "live-from-s2") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never received live-from-s2; seen:\n%s", joined)
		}
		time.Sleep(15 * time.Millisecond)
	}
}
