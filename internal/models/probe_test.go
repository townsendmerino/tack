package models

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/server/goinfer/goinfertest"
)

// TestProbe: each kind of server is reported as `tack doctor` shows it, and the probe never starts or loads anything:
// an on-demand server that is idle or down is left so (no /tack/start, no start command), and a child is not run.
func TestProbe(t *testing.T) {
	ctx := context.Background()
	dir, err := os.MkdirTemp("/tmp", "tkprobe") // short: a child's admin socket path must fit in 103 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("k\n"), 0o600)

	remote := httptest.NewServer(goinfertest.NewScripted("q", 16384))
	defer remote.Close()
	idle := &fakeServe{state: "idle", lockKey: "k"}
	idleTS := httptest.NewServer(idle)
	defer idleTS.Close()
	ready := &fakeServe{state: "ready", lockKey: "k"}
	readyTS := httptest.NewServer(ready)
	defer readyTS.Close()
	down := httptest.NewServer(nil)
	downURL := down.URL
	down.Close()
	model := filepath.Join(dir, "m.gguf")
	os.WriteFile(model, []byte("x"), 0o600)

	cfg := &config.Config{Servers: map[string]config.Server{
		"remote":       {Kind: config.KindRemote, URL: remote.URL, Model: "q"},
		"wrong-model":  {Kind: config.KindRemote, URL: remote.URL, Model: "other"},
		"remote-down":  {Kind: config.KindRemote, URL: downURL},
		"idle":         {Kind: config.KindRemote, URL: idleTS.URL, TokenFile: tok, Model: "q", OnDemand: true},
		"ready":        {Kind: config.KindRemote, URL: readyTS.URL, TokenFile: tok, Model: "q", OnDemand: true},
		"down-start":   {Kind: config.KindRemote, URL: downURL, TokenFile: tok, OnDemand: true, Start: []string{"/nonexistent/start-it"}},
		"down-nostart": {Kind: config.KindRemote, URL: downURL, TokenFile: tok, OnDemand: true},
		"child-nomodel": {Kind: config.KindChild, Binary: "/nonexistent/goinfer-serve", ModelPath: filepath.Join(dir, "none.gguf"),
			Model: "m", Ctx: 4096},
		"child-nobinary": {Kind: config.KindChild, Binary: "/nonexistent/goinfer-serve", ModelPath: model, Model: "m", Ctx: 4096},
	}}
	cases := []struct {
		name, want string
		ok         bool
	}{
		{"remote", "serves q, window 16384 tokens", true},
		{"wrong-model", `does not serve "other"`, false},
		{"remote-down", "goinfer@remote-down", false},
		{"idle", "on demand, idle; loads at first use", true},
		{"ready", "serves q, window 16384 tokens", true},
		{"down-start", "on demand, not running; starts at first use (/nonexistent/start-it)", true},
		{"down-nostart", "on demand with no start command", false},
		{"child-nomodel", "model file", false},
		{"child-nobinary", "goinfer-serve", false},
		{"absent", `no server "absent"`, false},
	}
	for _, c := range cases {
		line, err := Probe(ctx, cfg, c.name, dir, false, nil)
		got := line
		if err != nil {
			got = err.Error()
		}
		if (err == nil) != c.ok || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, %v; want ok=%v and %q", c.name, line, err, c.ok, c.want)
		}
	}
	if idle.starts != 0 || idle.state != "idle" {
		t.Errorf("the probe started the idle server: %d starts, state %s", idle.starts, idle.state)
	}
}
