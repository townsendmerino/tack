package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestModelsList: queries live remote servers for /v1/models, does not start child or on-demand servers, and reports
// errors cleanly when a named server is unknown or unreachable.
func TestModelsList(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"qwen3-8b","context_window":16384,"fast_model":"qwen3-8b-fast"}]}`)
	}))
	defer ts.Close()

	dir := t.TempDir()
	modelFile := filepath.Join(dir, "m.gguf")
	if err := os.WriteFile(modelFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.toml")
	body := fmt.Sprintf(`main = "remote"
state_dir = %q

[servers.remote]
kind = "goinfer-remote"
url = %q
model = "qwen3-8b"

[servers.mac]
kind = "goinfer-child"
binary = "/nonexistent/goinfer-serve"
model_path = %q
model = "local-8b"
ctx = 8192

[servers.nobara]
kind = "goinfer-remote"
url = "http://127.0.0.1:1"
model = "qwen3.6-35b"
on_demand = true
`, filepath.Join(dir, "state"), ts.URL, modelFile)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{"models", "list", "-config", cfg}, &stdout, &stderr); code != exitOK {
		t.Fatalf("models list: exit %d, stderr=%s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"remote", "qwen3-8b", "16384", "qwen3-8b-fast", "ready",
		"mac", "local-8b", "8192", "configured (child; not started)",
		"nobara", "qwen3.6-35b", "on-demand (not started)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	// Unknown -server fails loudly.
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{"models", "list", "-config", cfg, "-server", "nope"}, &stdout, &stderr); code != exitError {
		t.Fatalf("unknown server: exit %d, want %d", code, exitError)
	}
}
