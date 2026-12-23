package models

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/server/openai"
)

// TestOpenMakesAnOpenAISource: an openai-remote server is a source over the OpenAI-compatible client, which serves
// the configured model with the window /v1/models lists.
func TestOpenMakesAnOpenAISource(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"object":"list","data":[{"id":"qwen","context_window":32768},{"id":"other"}]}`)
	}))
	t.Cleanup(ts.Close)
	cfg := &config.Config{Servers: map[string]config.Server{"box": {Kind: config.KindOpenAI, URL: ts.URL, Model: "qwen"}}}
	src, err := Open(cfg, "box", t.TempDir(), ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := src.Ensure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.(*openai.Client); !ok || srv.Name() != "openai@box" || src.Model() != "qwen" || src.Window() != 32768 {
		t.Errorf("server %T named %q, model %q, window %d", srv, srv.Name(), src.Model(), src.Window())
	}
}

// TestRemoteFallbackCtxWindow: when an openai-remote or goinfer-remote server omits context_window in /v1/models,
// config.Server.Ctx provides the fallback window for both Open and Probe, while a server-reported window wins when
// present.
func TestRemoteFallbackCtxWindow(t *testing.T) {
	noWin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tack/status":
			io.WriteString(w, `{"state":"ready"}`)
		case "/v1/models":
			io.WriteString(w, `{"object":"list","data":[{"id":"qwen"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(noWin.Close)

	withWin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"object":"list","data":[{"id":"qwen","context_window":32768}]}`)
	}))
	t.Cleanup(withWin.Close)

	cfg := &config.Config{Servers: map[string]config.Server{
		"ollama":     {Kind: config.KindOpenAI, URL: noWin.URL + "/v1", Model: "qwen", Ctx: 16384},
		"remote":     {Kind: config.KindRemote, URL: noWin.URL, Model: "qwen", Ctx: 16384},
		"ondemand":   {Kind: config.KindRemote, URL: noWin.URL, Model: "qwen", Ctx: 16384, OnDemand: true},
		"overridden": {Kind: config.KindOpenAI, URL: withWin.URL, Model: "qwen", Ctx: 16384},
	}}

	for name, want := range map[string]int{
		"ollama":     16384,
		"remote":     16384,
		"ondemand":   16384,
		"overridden": 32768,
	} {
		src, err := Open(cfg, name, t.TempDir(), nil)
		if err != nil {
			t.Fatalf("%s Open: %v", name, err)
		}
		if _, err := src.Ensure(context.Background()); err != nil {
			t.Fatalf("%s Ensure: %v", name, err)
		}
		if got := src.Window(); got != want {
			t.Errorf("%s Window = %d, want %d", name, got, want)
		}
		line, err := Probe(context.Background(), cfg, name, t.TempDir(), false, nil, nil)
		if err != nil {
			t.Fatalf("%s Probe: %v", name, err)
		}
		if wantStr := "16384"; want == 32768 {
			if line != "serves qwen, window 32768 tokens" {
				t.Errorf("%s Probe = %q, want server-reported 32768", name, line)
			}
		} else if !strings.Contains(line, "serves qwen") || !strings.Contains(line, wantStr) {
			t.Errorf("%s Probe = %q, want fallback window %s reported", name, line, wantStr)
		}
	}
}
