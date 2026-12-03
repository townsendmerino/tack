package main

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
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

	o := opener{c: c, ws: ws, mode: proto.ModePlan}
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
