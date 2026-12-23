package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	loading := httptest.NewServer(&fakeServe{state: "loading", loads: 100, lockKey: "k"})
	defer loading.Close()
	busy := httptest.NewServer(&fakeServe{state: "busy", lockKey: "k"})
	defer busy.Close()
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
		"loading":      {Kind: config.KindRemote, URL: loading.URL, TokenFile: tok, Model: "q", OnDemand: true},
		"busy":         {Kind: config.KindRemote, URL: busy.URL, TokenFile: tok, Model: "q", OnDemand: true},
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
		{"idle", "on demand, idle; loads at first use; window unknown until it loads", true},
		{"ready", "serves q, window 16384 tokens", true},
		{"loading", "on demand, loading; window unknown until it is ready", true},
		{"busy", "on demand, busy; window unknown until it is ready", true},
		{"down-start", "on demand, not running; starts at first use (/nonexistent/start-it); window unknown until it loads", true},
		{"down-nostart", "on demand with no start command", false},
		{"child-nomodel", "model file", false},
		{"child-nobinary", "goinfer-serve", false},
		{"absent", `no server "absent"`, false},
	}
	for _, c := range cases {
		line, err := Probe(ctx, cfg, c.name, dir, false, nil, nil)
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

// TestProbeKindsAndRefusals: an openai-compatible server is probed through its own client; a token tack serve refuses
// (401, 403) fails at once; an on-demand server that answers with an error (500) or is not there at all (an unresolvable
// host) fails, even with a start command, since only a refused connection means "not started yet"; and a ready server is
// read without being asked to start.
func TestProbeKindsAndRefusals(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte("k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	openai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"object":"list","data":[{"id":"q","object":"model"}]}`))
	}))
	defer openai.Close()
	refusing := func(status int) string {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		t.Cleanup(ts.Close)
		return ts.URL
	}
	ready := &fakeServe{state: "ready", lockKey: "k"}
	readyTS := httptest.NewServer(ready)
	defer readyTS.Close()
	start := []string{"/nonexistent/start-it"}
	cfg := &config.Config{Servers: map[string]config.Server{
		"openai":   {Kind: config.KindOpenAI, URL: openai.URL, Model: "q"},
		"401":      {Kind: config.KindRemote, URL: refusing(401), TokenFile: tok, OnDemand: true, Start: start},
		"403":      {Kind: config.KindRemote, URL: refusing(403), TokenFile: tok, OnDemand: true, Start: start},
		"500":      {Kind: config.KindRemote, URL: refusing(500), TokenFile: tok, OnDemand: true, Start: start},
		"no-host":  {Kind: config.KindRemote, URL: "http://tack-doctor.invalid:8091", TokenFile: tok, OnDemand: true, Start: start},
		"ready-od": {Kind: config.KindRemote, URL: readyTS.URL, TokenFile: tok, Model: "q", OnDemand: true, Start: start},
	}}
	cases := []struct {
		name, want string
		ok         bool
	}{
		{"openai", "serves q", true},
		{"401", "refused the token", false},
		{"403", "refused the token", false},
		{"500", "500", false},
		{"no-host", "tack-doctor.invalid", false},
		{"ready-od", "serves q, window 16384 tokens", true},
	}
	for _, c := range cases {
		line, err := Probe(ctx, cfg, c.name, dir, false, nil, nil)
		got := line
		if err != nil {
			got = err.Error()
		}
		if (err == nil) != c.ok || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, %v; want ok=%v and %q", c.name, line, err, c.ok, c.want)
		}
	}
	if ready.starts != 0 {
		t.Errorf("the ready server was asked to start %d times", ready.starts)
	}
}

// TestProbeLoad: with load, a goinfer-child is started from a directory of its own (<name>-doctor, never the daemon's
// <name>) and its model loaded, once; without load it is not started at all. At warning memory pressure the model is not
// loaded. The reading is the test's, so the machine's own does not matter (#269).
func TestProbeLoad(t *testing.T) {
	t.Setenv("TACK_FAKE_GOINFER", "1")
	dir, err := os.MkdirTemp("/tmp", "tkload")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	model := filepath.Join(dir, "m.gguf")
	if err := os.WriteFile(model, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Servers: map[string]config.Server{
		"mac": {Kind: config.KindChild, Binary: os.Args[0], ModelPath: model, Model: "m", Ctx: 8192, Args: []string{"-backend", "cpu"},
			IdleUnload: config.Duration{Duration: time.Hour}, IdleExit: config.Duration{Duration: time.Hour}},
	}}
	line, err := Probe(context.Background(), cfg, "mac", dir, false, nil, nil)
	if err != nil || !strings.Contains(line, "fit not checked") || !strings.Contains(line, "window unknown until it loads") {
		t.Fatalf("no load: %q, %v", line, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "goinfer")); !os.IsNotExist(err) {
		t.Fatalf("no load, yet the child's directory exists: %v", err)
	}
	at := func(p Pressure) func() (Pressure, error) { return func() (Pressure, error) { return p, nil } }
	report := filepath.Join(dir, "goinfer", "mac-doctor", "fake.json")
	if line, err := Probe(context.Background(), cfg, "mac", dir, true, nil, at(PressureWarning)); err == nil ||
		!strings.Contains(err.Error(), "memory pressure is warning") {
		t.Fatalf("a load at warning pressure: %q, %v; want it refused", line, err)
	}
	if b, err := os.ReadFile(report); err == nil {
		var r fakeReport
		if err := json.Unmarshal(b, &r); err != nil || r.Loads != 0 {
			t.Fatalf("at warning pressure the model was loaded: %+v, %v", r, err)
		}
	}
	line, err = Probe(context.Background(), cfg, "mac", dir, true, nil, at(PressureNormal))
	if err != nil || line == "" {
		t.Fatalf("load: %q, %v", line, err)
	}
	var r fakeReport
	b, err := os.ReadFile(report)
	if err != nil {
		t.Fatalf("the load's child did not run from mac-doctor: %v", err)
	}
	if err := json.Unmarshal(b, &r); err != nil || r.Loads != 1 {
		t.Fatalf("report %+v, %v", r, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "goinfer", "mac")); !os.IsNotExist(err) {
		t.Errorf("the load touched the daemon's directory: %v", err)
	}
}

// TestLoadedLine: a loaded child's line is goinfer's fit line and decode path, then the window from its plan, or
// "window unknown" when the plan reports none.
func TestLoadedLine(t *testing.T) {
	p := Plan{FitLine: "fit: 32768-token cap needs 1.8 GB KV", DecodePath: "cpu (int4)", ContextWindow: 32768}
	if got, want := loadedLine(p), "fit: 32768-token cap needs 1.8 GB KV; decode path cpu (int4); window 32768 tokens"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := loadedLine(Plan{}); got != "loaded; goinfer printed no fit line; window unknown: goinfer did not report one" {
		t.Errorf("no plan: %q", got)
	}
}

// TestProbeLoadSocketPathBudget: when <stateDir>/goinfer/<name>/admin.sock fits in 103 bytes (97..103 bytes, as with a
// 15..21-char server name under macOS's Application Support directory) so the daemon itself can run, `tack doctor -load`
// does not fail solely because appending "-doctor" would exceed 103 bytes. When the daemon's own admin.sock exceeds 103
// bytes, both `tack doctor` and `tack doctor -load` fail with an actionable remediation hint.
func TestProbeLoadSocketPathBudget(t *testing.T) {
	t.Setenv("TACK_FAKE_GOINFER", "1")
	base, err := os.MkdirTemp("/tmp", "tkb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	model := filepath.Join(base, "m.gguf")
	if err := os.WriteFile(model, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pad stateDir so len(filepath.Join(stateDir, "goinfer", okName, "admin.sock")) == 100 (<= 103),
	// while appending "-doctor" would make it 107 (> 103).
	const okName = "qwen25-7b-metal"
	padLen := 100 - len(filepath.Join(base, "goinfer", okName, "admin.sock")) - 1
	if padLen <= 0 {
		t.Fatalf("unexpected base length %d for %q", len(base), base)
	}
	stateDir := filepath.Join(base, strings.Repeat("s", padLen))
	if n := len(filepath.Join(stateDir, "goinfer", okName, "admin.sock")); n != 100 {
		t.Fatalf("daemon admin.sock length = %d, want 100", n)
	}
	if n := len(filepath.Join(stateDir, "goinfer", okName+"-doctor", "admin.sock")); n <= 103 {
		t.Fatalf("doctor admin.sock length = %d, want > 103", n)
	}

	tooLongName := okName + "-overflow" // 109 bytes even without -doctor
	cfg := &config.Config{Servers: map[string]config.Server{
		okName: {Kind: config.KindChild, Binary: os.Args[0], ModelPath: model, Model: "m", Ctx: 8192,
			Args: []string{"-backend", "cpu"}, IdleUnload: config.Duration{Duration: time.Hour}, IdleExit: config.Duration{Duration: time.Hour}},
		tooLongName: {Kind: config.KindChild, Binary: os.Args[0], ModelPath: model, Model: "m", Ctx: 8192,
			Args: []string{"-backend", "cpu"}, IdleUnload: config.Duration{Duration: time.Hour}, IdleExit: config.Duration{Duration: time.Hour}},
	}}
	normal := func() (Pressure, error) { return PressureNormal, nil }

	if line, err := Probe(context.Background(), cfg, okName, stateDir, false, nil, normal); err != nil {
		t.Fatalf("Probe(load=false) on 100-byte daemon sock: %q, %v", line, err)
	}
	if line, err := Probe(context.Background(), cfg, okName, stateDir, true, nil, normal); err != nil || !strings.Contains(line, "window 8192 tokens") {
		t.Fatalf("Probe(load=true) on 100-byte daemon sock (107 with -doctor): %q, %v", line, err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "goinfer", okName)); !os.IsNotExist(err) {
		t.Errorf("Probe(load=true) touched daemon dir: %v", err)
	}

	for _, load := range []bool{false, true} {
		_, err := Probe(context.Background(), cfg, tooLongName, stateDir, load, nil, normal)
		if err == nil || !strings.Contains(err.Error(), "set a shorter state_dir in config.toml or a shorter server name") {
			t.Errorf("Probe(load=%v) on 109-byte daemon sock = %v; want actionable remediation error", load, err)
		}
	}
}
