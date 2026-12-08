package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/loop"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
	"github.com/townsendmerino/tack/internal/store"
)

// startCore serves an in-process Core whose model is h, and returns an initialized client and its events, routed as
// run routes the daemon's.
func startCore(t *testing.T, h http.Handler) (*core.Client, <-chan proto.SessionEventParams) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := core.New(ctx, core.Options{Store: st, Version: "test", ClientToken: "tok", Servers: []string{"goinfer@local"},
		Budget: loop.Budget{MaxRequests: 8, MaxToolCalls: 8, MaxWall: time.Minute, MaxTokens: 64, TurnTokens: 1 << 20,
			MaxErrors: 8, SessionTokens: 1 << 20, SessionToolCalls: 100},
		Source: func(string) (models.Source, error) { return models.NewRemote("local", ts.URL, "", "", nil), nil }})
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close() })
	go c.Serve(ctx, b)
	cl := core.NewClient(a)
	events := make(chan proto.SessionEventParams, 4096)
	cl.OnEvent = func(p proto.SessionEventParams) {
		if p.Event.Type != proto.EvAssistantDelta {
			events <- p
		}
	}
	go func() { <-cl.Done(); close(events) }()
	if err := cl.Call(proto.MethodInitialize, proto.InitializeParams{Client: proto.ClientInfo{Name: "t", Version: "0"}, Protocol: proto.Version, Token: "tok"}, nil); err != nil {
		t.Fatal(err)
	}
	return cl, events
}

func workspace(t *testing.T) string {
	d := filepath.Join(t.TempDir(), "repo")
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "a.go"), []byte("package a\n"), 0o644)
	return d
}

func opts() driveOptions {
	return driveOptions{TurnCap: time.Minute, Heartbeat: time.Minute, Started: time.Now(), Index: "1/1"}
}

// TestDriveConversation: each prompt is its own turn, sent after the turn before it ended (a prompt sent early would be
// refused as busy), and each turn's stop, requests and peak prompt are recorded from the session's events.
func TestDriveConversation(t *testing.T) {
	text := func(s string) proto.ModelBlock { return proto.ModelBlock{Type: "text", Text: s} }
	read := proto.ModelBlock{Type: "tool_use", ID: "c1", Name: "read", Input: []byte(`{"path":"a.go"}`)}
	script := goinfertest.NewScripted("m", 16384,
		goinfertest.Reply{Body: goinfertest.SSEWithReuse("tool_use", 900, 0, 5, read)},
		goinfertest.Reply{Body: goinfertest.SSEWithReuse("end_turn", 1200, 0, 5, text("it is package a"))},
		goinfertest.Reply{Body: goinfertest.SSEWithReuse("end_turn", 1500, 0, 5, text("nothing else"))})
	cl, events := startCore(t, script)
	conv := conversation{Name: "c", Repo: "r", Rev: "v", Prompts: []string{"what is in a.go?", "and anything else?"}}
	res := driveConversation(cl, events, conv, workspace(t), opts(), io.Discard)
	if res.Err != "" || res.Session == "" {
		t.Fatalf("err %q session %q", res.Err, res.Session)
	}
	if len(res.Turns) != 2 {
		t.Fatalf("turns: %+v", res.Turns)
	}
	want := []turnResult{{Prompt: conv.Prompts[0], Stop: proto.StopEndTurn, Requests: 2, PeakPrompt: 1200},
		{Prompt: conv.Prompts[1], Stop: proto.StopEndTurn, Requests: 1, PeakPrompt: 1500}}
	for i, w := range want {
		g := res.Turns[i]
		g.Seconds = 0
		if g != w {
			t.Errorf("turn %d: got %+v, want %+v", i+1, g, w)
		}
	}
	if script.Left() != 0 {
		t.Errorf("%d replies left: a prompt was not sent", script.Left())
	}
}

// hang answers /v1/models as the scripted server does and holds every message request open until its client goes
// or stop closes.
type hang struct {
	*goinfertest.Scripted
	stop chan struct{}
}

func (h hang) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/messages" {
		select {
		case <-r.Context().Done():
		case <-h.stop:
		}
		return
	}
	h.Scripted.ServeHTTP(w, r)
}

// TestDriveTurnCap: a turn past its cap is cancelled, recorded as "cap", and stops its conversation, without stopping
// the conversations after it; the prompts it never sent still count in Scripted.
func TestDriveTurnCap(t *testing.T) {
	h := hang{goinfertest.NewScripted("m", 16384), make(chan struct{})}
	cl, events := startCore(t, h)
	t.Cleanup(func() { close(h.stop) }) // before the server's Close, which waits for its handlers
	o := opts()
	o.TurnCap = 300 * time.Millisecond
	conv := conversation{Name: "c", Repo: "r", Rev: "v", Prompts: []string{"one", "two"}}
	res := driveConversation(cl, events, conv, workspace(t), o, io.Discard)
	if len(res.Turns) != 1 || res.Turns[0].Stop != "cap" || !strings.Contains(res.Err, "ran past") || res.fatal || res.Scripted != 2 {
		t.Fatalf("got %+v", res)
	}
}

func TestParseSuite(t *testing.T) {
	got, err := parseSuite("# c\n== a\nrepo /r\nrev abc\nfirst?\n\nsecond?\n== b\nrepo /s\nrev def\nonly\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Repo != "/r" || got[0].Rev != "abc" || strings.Join(got[0].Prompts, "|") != "first?|second?" ||
		got[1].Name != "b" || len(got[1].Prompts) != 1 {
		t.Fatalf("got %+v", got)
	}
	for name, bad := range map[string]string{
		"empty":            "# nothing\n",
		"prompt first":     "hello\n== a\nrepo /r\nrev x\np\n",
		"no rev":           "== a\nrepo /r\np\n",
		"no prompts":       "== a\nrepo /r\nrev x\n",
		"duplicate name":   "== a\nrepo /r\nrev x\np\n== a\nrepo /r\nrev x\np\n",
		"name with a path": "== a/b\nrepo /r\nrev x\np\n",
	} {
		if _, err := parseSuite(bad); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCheckConfig(t *testing.T) {
	def, err := config.StateDir()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		cfg     config.Config
		history bool
		ok      bool
	}{
		"own state dir":           {config.Config{StateDir: t.TempDir()}, false, true},
		"no state dir":            {config.Config{}, false, false},
		"the default":             {config.Config{StateDir: def + "/"}, false, false},
		"history on":              {config.Config{StateDir: t.TempDir(), Run: config.Run{History: true}}, false, false},
		"history on, allowed":     {config.Config{StateDir: t.TempDir(), Run: config.Run{History: true}}, true, true},
		"the default, history ok": {config.Config{StateDir: def, Run: config.Run{History: true}}, true, false},
		"own and bundle-v1":       {config.Config{StateDir: t.TempDir(), Run: config.Run{Profile: "bundle-v1"}}, false, true},
	} {
		if err := checkConfig(&tc.cfg, tc.history); (err == nil) != tc.ok {
			t.Errorf("%s: err %v", name, err)
		}
	}
}

// TestCheckout: the clone is at the pinned commit, not the source's HEAD; a second run reuses it; a clone at another
// commit or with changes is refused, never reset.
func TestCheckout(t *testing.T) {
	src := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(src, "init", "-q")
	os.WriteFile(filepath.Join(src, "f"), []byte("1"), 0o644)
	git(src, "add", "f")
	git(src, "commit", "-q", "-m", "one")
	first := git(src, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(src, "f"), []byte("2"), 0o644)
	git(src, "commit", "-q", "-am", "two")

	dir := filepath.Join(t.TempDir(), "work", "c")
	c := conversation{Name: "c", Repo: src, Rev: first[:10]}
	if _, err := checkout(c, dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "f")); string(b) != "1" {
		t.Fatalf("checked out %q, want the pinned commit's 1", b)
	}
	if _, err := checkout(c, dir); err != nil {
		t.Fatalf("reuse: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644)
	if _, err := checkout(c, dir); err == nil || !strings.Contains(err.Error(), "has changes") {
		t.Fatalf("dirty clone: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "f")); string(b) != "x" {
		t.Fatal("a refused clone was changed")
	}
	if _, err := checkout(conversation{Name: "c", Repo: src, Rev: "HEAD"}, dir); err == nil || !strings.Contains(err.Error(), "not") {
		t.Fatalf("clone at another commit: %v", err)
	}
}

// TestCheckedInFiles: the suite and the example config in this directory are what a run uses, so they must pass the
// checks run makes before its first request.
func TestCheckedInFiles(t *testing.T) {
	b, err := os.ReadFile("suite-v1.txt")
	if err != nil {
		t.Fatal(err)
	}
	suite, err := parseSuite(string(b))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range suite {
		if len(c.Rev) != 40 {
			t.Errorf("%s: rev %q is not a full commit id", c.Name, c.Rev)
		}
	}
	cfg, err := config.Load("config-example.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	if cfg.Run.Profile != "bundle-v1" {
		t.Errorf("profile %q: the replay reads each log as bundle-v1", cfg.Run.Profile)
	}
}
