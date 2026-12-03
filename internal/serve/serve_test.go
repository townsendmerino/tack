package serve

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/townsendmerino/tack/internal/eval"
	"github.com/townsendmerino/tack/internal/models"
	"github.com/townsendmerino/tack/internal/server/goinfer"
)

// The tests run this binary as goinfer-serve: with TACK_FAKE_GOINFER=1 it serves the flags, auth and admin routes the
// supervisor uses, as internal/models' tests do.
//
// With TACK_TEST_TIMED_RUN=<lock path> it is a timed run in a process of its own, taking the lock as timing_lock.py's
// acquire() does for one: open O_RDWR|O_CREAT, flock LOCK_EX|LOCK_NB, truncate and write its record. It says "held" on
// stdout and waits to be killed, or prints why it could not and exits 75, as `timing_lock.py run` refuses.
func TestMain(m *testing.M) {
	if path := os.Getenv("TACK_TEST_TIMED_RUN"); path != "" {
		timedRun(path)
		return
	}
	if os.Getenv("TACK_FAKE_GOINFER") == "1" {
		fakeGoinfer(os.Args[1:])
		return
	}
	os.Exit(m.Run())
}

func fakeGoinfer(args []string) {
	if len(args) == 1 && args[0] == "--version" { // the release tack pins, as goinfer-serve prints it
		fmt.Printf("goinfer-serve %s\nbackends: cpu cuda\n", models.GoinferVersion)
		return
	}
	fs := flag.NewFlagSet("fake", flag.ExitOnError)
	addr := fs.String("addr", "", "")
	sock := fs.String("admin-socket", "", "")
	fs.String("session-dir", "", "")
	ctxN := fs.Int("ctx", 0, "")
	fs.String("backend", "", "")
	_ = fs.Parse(args)
	key := os.Getenv("GOINFER_API_KEY")
	loaded := ""
	api := http.NewServeMux()
	api.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != key {
			w.WriteHeader(401)
			return
		}
		data := []map[string]any{}
		if loaded != "" {
			// fast_model as goinfer v0.24.1 advertises it, with -fast-alias on by default: the thinking-off alias the
			// summarizer asks for.
			data = append(data, map[string]any{"id": loaded, "context_window": *ctxN, "fast_model": loaded + "-fast"})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	api.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		if d, err := time.ParseDuration(os.Getenv("TACK_FAKE_GOINFER_STREAM_SLEEP")); err == nil {
			w.Header().Set("Content-Type", "text/event-stream") // the stream opens, then its body comes slowly
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			for range 20 {
				time.Sleep(d / 20)
				if _, err := fmt.Fprint(w, "data: {}\n\n"); err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
			return
		}
		if d, err := time.ParseDuration(os.Getenv("TACK_FAKE_GOINFER_MESSAGES_SLEEP")); err == nil {
			time.Sleep(d) // a long prefill and generation
		}
		fmt.Fprint(w, `{}`)
	})
	admin := http.NewServeMux()
	admin.HandleFunc("POST /admin/models/fit", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"fits":null,"unknown":"not built","decode_path":"unknown"}`)
	})
	admin.HandleFunc("POST /admin/models/load", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Name string }
		json.NewDecoder(r.Body).Decode(&req)
		if d, err := time.ParseDuration(os.Getenv("TACK_FAKE_GOINFER_LOAD_SLEEP")); err == nil {
			time.Sleep(d) // a large model's load
		}
		loaded = req.Name
		fmt.Fprintf(os.Stderr, "  decode path: cuda-resident (int4)\n  fit: %d-token cap needs 0.9 GB KV\n", *ctxN)
		fmt.Fprint(w, `{"status":"loaded"}`)
	})
	admin.HandleFunc("POST /admin/models/unload", func(w http.ResponseWriter, r *http.Request) { loaded = ""; fmt.Fprint(w, `{}`) })
	admin.HandleFunc("GET /admin/status", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"generations_inflight":0}`) })
	al, err := net.Listen("unix", *sock)
	if err != nil {
		os.Exit(1)
	}
	go http.Serve(al, admin)
	go http.ListenAndServe(*addr, api)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	os.Exit(0)
}

const key = "the-serve-key"

// front is a Front over this binary as goinfer-serve, with the lock check given and a shared hold that holds nothing,
// behind an HTTP test server.
//
// The load guard reads the memory pressure through models.ChildConfig.Pressure, which front sets to "normal": the tests
// are about the front, and must not depend on what else the machine running them is doing (#159).
func front(t *testing.T, idle time.Duration, lock func() error) (*Front, *httptest.Server) {
	t.Helper()
	return frontWithPressure(t, idle, lock, func() (models.Pressure, error) { return models.PressureNormal, nil })
}

// noHold is a shared hold of the timing lock that holds nothing.
func noHold() (func() error, error) { return func() error { return nil }, nil }

// frontWithPressure is front with the load guard's memory-pressure reading given; nil reads the machine's own.
func frontWithPressure(t *testing.T, idle time.Duration, lock func() error, pressure func() (models.Pressure, error)) (*Front, *httptest.Server) {
	t.Helper()
	return newFront(t, idle, setup{check: lock, pressure: pressure})
}

// setup is what newFront is given: the lock's check and shared hold (nil: noHold), the pressure reading (nil: the
// machine's own), and the clock (nil: time.Now).
type setup struct {
	check    func() error
	hold     func() (func() error, error)
	pressure func() (models.Pressure, error)
	now      func() time.Time
	log      io.Writer
}

// newFront is front with its setup given.
func newFront(t *testing.T, idle time.Duration, s setup) (*Front, *httptest.Server) {
	t.Helper()
	if s.hold == nil {
		s.hold = noHold
	}
	t.Setenv("TACK_FAKE_GOINFER", "1")
	dir, err := os.MkdirTemp("/tmp", "tksrv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f, err := New(Options{Key: key, CheckLock: s.check, HoldLock: s.hold, Log: s.log, Child: models.ChildConfig{Binary: os.Args[0], ModelPath: "/m/q.gguf", Model: "q",
		Ctx: 16384, Args: []string{"-backend", "cuda"}, Dir: dir, IdleUnload: idle, IdleExit: idle, Admission: true,
		Pressure: s.pressure, Now: s.now}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Stop() })
	ts := httptest.NewServer(f.Handler())
	t.Cleanup(ts.Close)
	return f, ts
}

func get(t *testing.T, ts *httptest.Server, method, path, auth string) (int, string) {
	t.Helper()
	code, body, err := request(ts, method, path, auth)
	if err != nil {
		t.Fatal(err)
	}
	return code, body
}

// request is get for a goroutine that is not the test's, which must not end the test: it returns the error.
func request(ts *httptest.Server, method, path, auth string) (int, string, error) {
	req, err := http.NewRequest(method, ts.URL+path, nil)
	if err != nil {
		return 0, "", err
	}
	if auth != "" {
		req.Header.Set("x-api-key", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func waitState(t *testing.T, f *Front, want State) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for f.Status().State != want {
		if time.Now().After(deadline) {
			t.Fatalf("state %+v; want %s", f.Status(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestNothingStartsWhileTheTimingLockIsHeld: a start while a timed run holds goinfer's timing lock starts nothing,
// and the front says busy, naming the holder, to the status route and to a model request alike (DESIGN §8.2).
func TestNothingStartsWhileTheTimingLockIsHeld(t *testing.T) {
	f, ts := front(t, time.Minute, func() error { return &LockHeldError{Err: errors.New("the timing lock is held by pid 7 (night.py)")} })
	if code, body := get(t, ts, "POST", "/tack/start", key); code != 200 || !strings.Contains(body, `"busy"`) || !strings.Contains(body, "pid 7") {
		t.Fatalf("start: %d %s; want busy naming the holder", code, body)
	}
	if code, body := get(t, ts, "GET", "/v1/models", key); code != 503 || !strings.Contains(body, "busy") {
		t.Fatalf("a model request: %d %s; want 503 busy", code, body)
	}
	if child, _ := f.sup.Running(); child {
		t.Fatal("a child was started while the timing lock was held")
	}
}

// TestTheFirstRequestLoadsThenIsProxied: the first model request starts the child and is answered 503 while the model
// loads; the status route says loading, then ready; then requests reach the child under its own key.
func TestTheFirstRequestLoadsThenIsProxied(t *testing.T) {
	f, ts := front(t, time.Minute, func() error { return nil })
	if code, body := get(t, ts, "GET", "/v1/models", key); code != 503 || !strings.Contains(body, "loading") {
		t.Fatalf("the first request: %d %s; want 503 loading", code, body)
	}
	waitState(t, f, Ready)
	if code, body := get(t, ts, "GET", "/tack/status", key); code != 200 || !strings.Contains(body, `"ready"`) || !strings.Contains(body, `"window":16384`) {
		t.Fatalf("status: %d %s", code, body)
	}
	if code, body := get(t, ts, "GET", "/v1/models", key); code != 200 || !strings.Contains(body, `"q"`) {
		t.Fatalf("a request once ready: %d %s; want the child's answer (it checks its own key)", code, body)
	}
}

// TestEveryRouteNeedsTheKey: without the key, or with another, every route is 401 and nothing starts.
func TestEveryRouteNeedsTheKey(t *testing.T) {
	f, ts := front(t, time.Minute, func() error { return nil })
	for _, r := range [][2]string{{"GET", "/tack/status"}, {"POST", "/tack/start"}, {"GET", "/v1/models"}} {
		for _, auth := range []string{"", "wrong"} {
			if code, _ := get(t, ts, r[0], r[1], auth); code != 401 {
				t.Errorf("%s %s with %q: %d, want 401", r[0], r[1], auth, code)
			}
		}
	}
	if f.Status().State != Idle {
		t.Fatalf("state %+v after unauthorized requests; want idle", f.Status())
	}
}

// TestIdleUnloadsThenExits: after the idle timeout without a request the model unloads and the child exits, and the
// front says it may exit too; until then it may not.
func TestIdleUnloadsThenExits(t *testing.T) {
	f, ts := front(t, 300*time.Millisecond, func() error { return nil })
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	if f.Tick(context.Background()) {
		t.Fatal("the front would exit with the model just loaded")
	}
	time.Sleep(400 * time.Millisecond)
	exit := f.Tick(context.Background())
	if child, _ := f.sup.Running(); child || f.Status().State != Idle || !exit {
		t.Fatalf("after the idle timeout: child %v, state %+v, exit %v; want no child, idle, exit", child, f.Status(), exit)
	}
}

// TestServeReturnsWhenIdle: Serve, ticking, returns once the front is idle with no child, leaving nothing running.
func TestServeReturnsWhenIdle(t *testing.T) {
	f, _ := front(t, 200*time.Millisecond, func() error { return nil })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), ln, f, 20*time.Millisecond) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return when idle")
	}
}

// TestALongRequestCountsAsUseUntilItEnds: a proxied request longer than the idle timeout is use until its end, not
// only at its start: a tick just after it ends keeps the model and the child.
func TestALongRequestCountsAsUseUntilItEnds(t *testing.T) {
	t.Setenv("TACK_FAKE_GOINFER_MESSAGES_SLEEP", "600ms")
	f, ts := front(t, 300*time.Millisecond, func() error { return nil })
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	began := time.Now()
	if code, body := get(t, ts, "POST", "/v1/messages", key); code != http.StatusOK {
		t.Fatalf("the proxied request: %d %s", code, body)
	}
	waitRequestEnd(t, f, began, 600*time.Millisecond)
	f.Tick(context.Background())
	if child, loaded := f.sup.Running(); !child || !loaded || f.Status().State != Ready {
		t.Fatalf("a tick just after a long request: child %v, loaded %v, state %+v; want the model kept", child, loaded, f.Status())
	}
}

// lockFile is goinfer's timing lock at a file of its own, checked and held shared as tack serve checks and holds it
// (cmd/tack/serve.go:serveLockError maps eval's *HeldError to a *LockHeldError, as heldAs does here). Its timed takes
// it as a timed run in another process does, and fails the test when it cannot.
type lockFile struct {
	t    *testing.T
	path string
}

func timingLock(t *testing.T) lockFile {
	t.Helper()
	t.Setenv("GOINFER_TIMING_LOCK", "") // restored after the test
	return lockFile{t, filepath.Join(t.TempDir(), "timing.lock")}
}

// heldAs is err as tack serve's front reads it.
func heldAs(err error) error {
	if _, held := errors.AsType[*eval.HeldError](err); held {
		return &LockHeldError{Err: err}
	}
	return err
}

func (l lockFile) check() error { return heldAs(eval.CheckTimingLock(l.path)) }

func (l lockFile) hold() (func() error, error) {
	h, err := eval.AcquireSharedTimingLock(l.path, "tack serve: q")
	if err != nil {
		return nil, heldAs(err)
	}
	return h.Release, nil
}

// setup is a front on this lock, at normal pressure, on the clock given (nil: time.Now).
func (l lockFile) setup(now func() time.Time) setup {
	return setup{check: l.check, hold: l.hold, now: now,
		pressure: func() (models.Pressure, error) { return models.PressureNormal, nil }}
}

// tryTimed takes the lock as a timed run, or returns why it cannot.
func (l lockFile) tryTimed() (release func(), err error) {
	// The run is another process: neither tack serve's token nor its own is this process's.
	tok := os.Getenv("GOINFER_TIMING_LOCK")
	os.Unsetenv("GOINFER_TIMING_LOCK")
	defer os.Setenv("GOINFER_TIMING_LOCK", tok)
	r, err := eval.AcquireTimingLock(l.path, "a timed run")
	if err != nil {
		return nil, err
	}
	return func() { r.Release() }, nil
}

func (l lockFile) timed() func() {
	l.t.Helper()
	release, err := l.tryTimed()
	if err != nil {
		l.t.Fatal(err)
	}
	return release
}

// loaders is the loaders' records the lock has now.
func (l lockFile) loaders() []string {
	files, _ := filepath.Glob(filepath.Join(l.path+".shared", "*.json"))
	return files
}

// testClock is a clock a test moves by hand, for the idle rules of the front and its supervisor alike.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// TestALoadHoldsTheTimingLockShared: a start takes goinfer's timing lock shared before the load begins and keeps it
// while the model is loaded, so a timed run asking for it is refused, naming tack serve, instead of starting into the
// load (#271). A check, as a day tool makes it, is not refused.
func TestALoadHoldsTheTimingLockShared(t *testing.T) {
	l := timingLock(t)
	f, ts := newFront(t, time.Hour, l.setup(nil))
	get(t, ts, "POST", "/tack/start", key)
	if n := len(l.loaders()); n != 1 {
		t.Fatalf("loaders as the start returns: %d; want tack serve's", n)
	}
	if _, err := l.tryTimed(); err == nil || !strings.Contains(err.Error(), "tack serve: q") {
		t.Fatalf("a timed run during the load: %v; want refused, naming tack serve", err)
	}
	waitState(t, f, Ready)
	if _, err := l.tryTimed(); err == nil || !strings.Contains(err.Error(), "tack serve: q") {
		t.Fatalf("a timed run with the model loaded: %v; want refused, naming tack serve", err)
	}
	if err := l.check(); err != nil {
		t.Fatalf("a day tool's check: %v; a loader does not hold it against one", err)
	}
}

// TestTheIdleUnloadReleasesTheTimingLock: once the idle timeout unloads the model and the child exits, the hold ends,
// and a timed run waiting for it takes the lock. The idle time passes on the test's clock.
func TestTheIdleUnloadReleasesTheTimingLock(t *testing.T) {
	l := timingLock(t)
	c := &testClock{t: time.Now()}
	f, ts := newFront(t, time.Hour, l.setup(c.now))
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	c.add(59 * time.Minute)
	f.Tick(context.Background())
	if child, _ := f.sup.Running(); !child || len(l.loaders()) != 1 {
		t.Fatalf("before the idle timeout: child %v, loaders %d; want the model kept and held", child, len(l.loaders()))
	}
	c.add(2 * time.Minute)
	f.Tick(context.Background())
	if child, _ := f.sup.Running(); child || f.Status().State != Idle {
		t.Fatalf("after the idle timeout: child %v, state %+v; want unloaded", child, f.Status())
	}
	if n := len(l.loaders()); n != 0 {
		t.Fatalf("loaders after the unload: %d; want none", n)
	}
	l.timed()()
}

// TestStoppingReleasesTheTimingLock: tack serve's exit (Serve returning, which stops the front) ends the hold.
func TestStoppingReleasesTheTimingLock(t *testing.T) {
	l := timingLock(t)
	f, ts := newFront(t, time.Hour, l.setup(nil))
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	if err := f.Stop(); err != nil {
		t.Fatal(err)
	}
	if n := len(l.loaders()); n != 0 {
		t.Fatalf("loaders after the stop: %d; want none", n)
	}
	l.timed()()
}

// TestAFailedLoadReleasesTheTimingLock: a load refused (here by memory pressure, after the child started) keeps the hold
// while the child is still on the box. A second start then keeps that one hold rather than taking another, and the
// tick that stops the child ends it.
func TestAFailedLoadReleasesTheTimingLock(t *testing.T) {
	l := timingLock(t)
	s := l.setup(nil)
	s.pressure = func() (models.Pressure, error) { return models.PressureWarning, nil }
	f, ts := newFront(t, time.Hour, s)
	get(t, ts, "POST", "/tack/start", key)
	if st := waitSettled(t, f); st.State != Failed {
		t.Fatalf("state %+v; want failed", st)
	}
	if child, _ := f.sup.Running(); !child || len(l.loaders()) != 1 {
		t.Fatalf("after the failed load: child %v, loaders %d; want the child running and still held", child, len(l.loaders()))
	}
	get(t, ts, "POST", "/tack/start", key)
	if st := waitSettled(t, f); st.State != Failed || len(l.loaders()) != 1 {
		t.Fatalf("a second start with the child still running: state %+v, loaders %d; want failed again, one hold", st, len(l.loaders()))
	}
	f.Tick(context.Background())
	if child, _ := f.sup.Running(); child {
		t.Fatal("the tick left the child of a failed load running")
	}
	if n := len(l.loaders()); n != 0 {
		t.Fatalf("loaders after a failed load: %d; want none", n)
	}
	l.timed()()
}

// TestAHoldFaultFailsTheStart: a lock that is readable but cannot be held (its loaders' directory is a file, so the
// record cannot be written) is not a timed run. The start fails, saying so, a model request is answered with that,
// and no hold is left behind; once the fault is gone, the next start loads.
func TestAHoldFaultFailsTheStart(t *testing.T) {
	l := timingLock(t)
	if err := os.WriteFile(l.path+".shared", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, ts := newFront(t, time.Hour, l.setup(nil))
	st := f.Start()
	if st.State != Failed || !strings.Contains(st.Message, "writing the loader's record") || strings.Contains(st.Message, "timed run") {
		t.Fatalf("a start that cannot write its record: %+v; want failed, naming the fault", st)
	}
	if code, body := get(t, ts, "GET", "/v1/models", key); code != http.StatusServiceUnavailable || !strings.Contains(body, "failed") || !strings.Contains(body, "writing the loader's record") {
		t.Fatalf("a model request: %d %s; want 503 failed, naming the fault", code, body)
	}
	if n := len(l.loaders()); n != 0 {
		t.Fatalf("loaders after the fault: %d; want none", n)
	}
	l.timed()() // and no hold was left behind
	os.Remove(l.path + ".shared")
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
}

// syncBuffer is a log the front writes from several goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestAnUnreadableLockStopsTheModel: the yield does not fail open. A check that cannot read the lock cannot say that no
// timed run holds it, so a loaded model is stopped, its hold ends, and the front says busy with the fault's own reason,
// never that a timed run holds the lock. The fault is logged once each time it changes, not on every request and
// tick. Once the lock reads again, a start loads.
func TestAnUnreadableLockStopsTheModel(t *testing.T) {
	l := timingLock(t)
	var fault atomic.Pointer[string]
	s := l.setup(nil)
	s.check = func() error {
		if e := fault.Load(); e != nil {
			return errors.New(*e)
		}
		return l.check()
	}
	log := &syncBuffer{}
	s.log = log
	f, ts := newFront(t, time.Hour, s)
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	fault.Store(new("timing lock: permission denied"))
	for range 3 {
		code, body := get(t, ts, "POST", "/v1/messages", key)
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "cannot be read") || !strings.Contains(body, "permission denied") || strings.Contains(body, "timed run holds") {
			t.Fatalf("a request with the lock unreadable: %d %s; want 503 busy, naming the fault", code, body)
		}
		f.Tick(context.Background())
	}
	if child, _ := f.sup.Running(); child || f.Status().State != Busy {
		t.Fatalf("child %v, state %+v; want the child stopped and busy", child, f.Status())
	}
	if n := len(l.loaders()); n != 0 {
		t.Fatalf("loaders with the lock unreadable: %d; want the hold ended", n)
	}
	if st := f.Start(); st.State != Busy || !strings.Contains(st.Message, "permission denied") {
		t.Fatalf("a start with the lock unreadable: %+v; want busy, naming the fault", st)
	}
	if n := strings.Count(log.String(), "permission denied"); n < 1 || strings.Count(log.String(), "checking goinfer's timing lock") != 1 {
		t.Fatalf("the log:\n%s\nwant the fault logged once by the check", log)
	}
	fault.Store(new("timing lock: input/output error")) // a new fault is logged again
	get(t, ts, "GET", "/tack/status", key)
	if n := strings.Count(log.String(), "checking goinfer's timing lock"); n != 2 {
		t.Fatalf("the log:\n%s\nwant a changed fault logged once more", log)
	}
	fault.Store(nil)
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	if n := len(l.loaders()); n != 1 {
		t.Fatalf("loaders once the lock reads again: %d; want tack serve's", n)
	}
	fault.Store(new("timing lock: input/output error")) // the last fault again, after a clean read, is a change
	get(t, ts, "GET", "/tack/status", key)
	if n := strings.Count(log.String(), "checking goinfer's timing lock"); n != 3 {
		t.Fatalf("the log:\n%s\nwant the fault logged again after the lock had read", log)
	}
}

// TestNoLockNamedIsBusyNamingIt: a front given an empty lock path (config always names one, so this is a fault) is busy
// with that reason on every try, never as a timed run.
func TestNoLockNamedIsBusyNamingIt(t *testing.T) {
	empty := lockFile{t, ""}
	g, ts := newFront(t, time.Hour, empty.setup(nil))
	for range 3 {
		if code, body := get(t, ts, "GET", "/v1/models", key); code != http.StatusServiceUnavailable || !strings.Contains(body, "no lock file is named") || strings.Contains(body, "timed run holds") {
			t.Fatalf("a model request with no lock named: %d %s; want 503 naming the fault", code, body)
		}
	}
	if child, _ := g.sup.Running(); child {
		t.Fatal("a child was started with no lock named")
	}
}

// timedRunCheck is the lock's check, but reporting a timed run while *on is true: a timed run that has the lock under a
// loaded model, however it came by it. The shared hold keeps one from taking it through timing_lock.py; the yield (G6)
// is the safety net for one that has it anyway.
func timedRunCheck(l lockFile, on *atomic.Bool) func() error {
	return func() error {
		if on.Load() {
			return &LockHeldError{Err: errors.New("the timing lock is held by pid 7 (a timed run)")}
		}
		return l.check()
	}
}

// TestATimedRunStartedLaterStopsTheModel (G6): a timed run that has the timing lock while the model is loaded does not
// run beside it. The next request is answered busy, the child is stopped, so the GPU is the run's, and the hold ends.
// Once the run is gone, a start holds the lock again and loads.
func TestATimedRunStartedLaterStopsTheModel(t *testing.T) {
	l := timingLock(t)
	var run atomic.Bool
	s := l.setup(nil)
	s.check = timedRunCheck(l, &run)
	f, ts := newFront(t, time.Hour, s)
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	run.Store(true)
	code, body := get(t, ts, "POST", "/v1/messages", key)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "busy") || !strings.Contains(body, "pid 7") {
		t.Fatalf("a request while a timed run holds the lock: %d %s; want 503 busy, naming it", code, body)
	}
	if child, _ := f.sup.Running(); child || f.Status().State != Busy {
		t.Fatalf("child %v, state %+v; want the child stopped and busy", child, f.Status())
	}
	if n := len(l.loaders()); n != 0 {
		t.Fatalf("loaders after the yield: %d; want the hold ended", n)
	}
	run.Store(false)
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	if n := len(l.loaders()); n != 1 {
		t.Fatalf("loaders after the load again: %d; want tack serve's", n)
	}
}

// TestTheIdleTickStopsTheModelForATimedRun (G6): with no request coming, the idle tick finds the timing lock held,
// stops the child, ends the hold and says busy.
func TestTheIdleTickStopsTheModelForATimedRun(t *testing.T) {
	l := timingLock(t)
	var run atomic.Bool
	s := l.setup(nil)
	s.check = timedRunCheck(l, &run)
	f, ts := newFront(t, time.Hour, s)
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	run.Store(true)
	f.Tick(context.Background())
	if child, _ := f.sup.Running(); child || f.Status().State != Busy {
		t.Fatalf("after a tick under the timing lock: child %v, state %+v; want the child stopped and busy", child, f.Status())
	}
	if n := len(l.loaders()); n != 0 {
		t.Fatalf("loaders after the yield: %d; want the hold ended", n)
	}
	if code, body := get(t, ts, "GET", "/tack/status", key); code != http.StatusOK || !strings.Contains(body, `"busy"`) {
		t.Fatalf("status under the timing lock: %d %s; want busy", code, body)
	}
}

// TestARequestTheClientDropsStillCountsAsUse: a client that hangs up mid-stream ends the proxied request with
// http.ErrAbortHandler; the request still counts as use until then, so a tick just after keeps the model.
func TestARequestTheClientDropsStillCountsAsUse(t *testing.T) {
	t.Setenv("TACK_FAKE_GOINFER_STREAM_SLEEP", "2s")
	f, ts := front(t, 300*time.Millisecond, func() error { return nil })
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	began := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/v1/messages", nil)
	req.Header.Set("x-api-key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	resp.Body.Read(buf) // the stream has begun
	time.Sleep(600 * time.Millisecond)
	cancel() // the client hangs up, past the idle timeout from the request's start
	resp.Body.Close()
	waitRequestEnd(t, f, began, 600*time.Millisecond) // the proxy notices, and its handler ends
	f.Tick(context.Background())
	if child, loaded := f.sup.Running(); !child || !loaded {
		t.Fatalf("a tick just after a dropped request: child %v, loaded %v; want the model kept", child, loaded)
	}
}

// waitRequestEnd waits until the front has recorded a request's end, at least d after began: the client can have the
// whole response before the proxy's handler returns, so what the handler does at the end is not done when Do returns.
func waitRequestEnd(t *testing.T, f *Front, began time.Time, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); f.activeAt().Sub(began) < d; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the front never recorded the request's end: active %s after it began", f.activeAt().Sub(began))
		}
	}
}

// TestTheFastAliasReachesTheMac: the summarizer asks for the model's thinking-off alias, which goinfer lists as
// fast_model in /v1/models (on by default since v0.24.0). Through tack serve, tack's own client still reads it: the
// proxy passes the child's answer through as it is.
func TestTheFastAliasReachesTheMac(t *testing.T) {
	f, ts := front(t, time.Minute, func() error { return nil })
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	ms, err := goinfer.New("goinfer@nobara", ts.URL, key, nil).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || ms[0].ID != "q" || ms[0].FastModel != "q-fast" {
		t.Fatalf("/v1/models through tack serve: %+v; want q with its fast alias q-fast", ms)
	}
}

// waitSettled waits for the front to leave Idle and Loading and returns where it stood.
func waitSettled(t *testing.T, f *Front) Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if st := f.Status(); st.State != Idle && st.State != Loading {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %+v; want it settled", f.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestALoadIsRefusedAtWarningPressure: a start while the memory pressure reads warning fails with the guard's message
// and starts no model (DESIGN §8.1); the reading is injected, so the answer does not depend on the host.
func TestALoadIsRefusedAtWarningPressure(t *testing.T) {
	f, ts := frontWithPressure(t, time.Minute, func() error { return nil },
		func() (models.Pressure, error) { return models.PressureWarning, nil })
	get(t, ts, "POST", "/tack/start", key)
	st := waitSettled(t, f)
	if st.State != Failed || !strings.Contains(st.Message, "memory pressure is warning") {
		t.Fatalf("status %+v; want failed with the memory-pressure refusal", st)
	}
}

// TestTheMachinesOwnPressureReadingGuardsTheLoad drives the real reading, models.MemoryPressure, through the front: a
// load is refused while the machine reads warning or worse, and reaches ready while it reads anything else. It
// compares the reading before and after the start; a reading that moved in between is no basis for either answer, and
// the test says so by skipping.
func TestTheMachinesOwnPressureReadingGuardsTheLoad(t *testing.T) {
	before, err := models.MemoryPressure()
	if err != nil {
		t.Skipf("the machine's memory pressure cannot be read: %v", err)
	}
	f, ts := frontWithPressure(t, time.Minute, func() error { return nil }, nil)
	get(t, ts, "POST", "/tack/start", key)
	st := waitSettled(t, f)
	after, err := models.MemoryPressure()
	if err != nil || after != before {
		t.Skipf("the machine's memory pressure moved during the run (%v, then %v, %v)", before, after, err)
	}
	if before >= models.PressureWarning {
		if st.State != Failed || !strings.Contains(st.Message, "memory pressure is "+before.String()) {
			t.Fatalf("pressure %v: status %+v; want the load refused", before, st)
		}
		return
	}
	if st.State != Ready {
		t.Fatalf("pressure %v: status %+v; want ready", before, st)
	}
}

func timedRun(path string) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT, 0o644)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Println("refused:", err)
		os.Exit(75)
	}
	host, _ := os.Hostname()
	rec, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "host": host, "label": "a timed run in its own process",
		"token": fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()), "mode": "exclusive", "cmd": "bench",
		"start": time.Now().Format("2006-01-02T15:04:05-07:00")})
	syscall.Ftruncate(fd, 0)
	syscall.Pwrite(fd, append(rec, '\n'), 0)
	fmt.Println("held")
	time.Sleep(time.Minute)
	os.Exit(1)
}

// startTimedRun runs a timed run in a process of its own (TestMain's TACK_TEST_TIMED_RUN) on the lock at path. It
// returns once the run holds the lock, with a stop that kills it; or, when the run was refused, nil and what it said.
func startTimedRun(t *testing.T, path string) (stop func(), refused string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "TACK_TEST_TIMED_RUN="+path, "GOINFER_TIMING_LOCK=")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n')
	if line != "held\n" {
		cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != 75 {
			t.Fatalf("the timed run said %q and exited %d; want held, or refused with 75", line, code)
		}
		return nil, line
	}
	stop = func() {
		cmd.Process.Kill()
		cmd.Wait()
	}
	t.Cleanup(stop)
	return stop, ""
}

// TestARealTimedRunKeepsTackServeOff: the yield path with real files and a real second process. A timed run that takes
// the lock exclusive, in its own process with the flock calls timing_lock.py makes, before tack serve loads: tack serve
// starts nothing and says busy, naming the run, to a start and to a model request. Once the run has exited, a start
// holds the lock shared and loads, and a second timed run is then refused (it would queue) until the model is gone.
func TestARealTimedRunKeepsTackServeOff(t *testing.T) {
	l := timingLock(t)
	f, ts := newFront(t, time.Hour, l.setup(nil))
	stop, refused := startTimedRun(t, l.path)
	if stop == nil {
		t.Fatalf("the first timed run was refused: %s", refused)
	}
	if code, body := get(t, ts, "POST", "/tack/start", key); code != 200 || !strings.Contains(body, `"busy"`) || !strings.Contains(body, "a timed run in its own process") {
		t.Fatalf("a start under the timed run: %d %s; want busy, naming it", code, body)
	}
	if code, body := get(t, ts, "GET", "/v1/models", key); code != http.StatusServiceUnavailable || !strings.Contains(body, "a timed run holds") {
		t.Fatalf("a model request under the timed run: %d %s; want 503 busy", code, body)
	}
	if child, _ := f.sup.Running(); child || len(l.loaders()) != 0 {
		t.Fatalf("under the timed run: child %v, loaders %d; want nothing started and no hold", child, len(l.loaders()))
	}
	stop()
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	if stop2, refused := startTimedRun(t, l.path); stop2 != nil || !strings.Contains(refused, "refused") {
		t.Fatalf("a timed run with the model loaded: %q; want refused, the run queueing behind tack serve", refused)
	}
	if err := f.Stop(); err != nil {
		t.Fatal(err)
	}
	if stop3, refused := startTimedRun(t, l.path); stop3 == nil {
		t.Fatalf("a timed run once tack serve stopped: refused %q; want it to hold the lock", refused)
	}
}

// TestTheFrontAnswersDuringALoad: the supervisor holds its lock for the whole of a load (models.Supervisor.Ensure),
// which for a large model is minutes. The front never calls the supervisor while holding its own lock, so during a
// load the status route, a start, a model request and the idle tick all answer at once, and so does the status route
// while a stop waits for the load to end.
//
// The load is held in the memory-pressure reading, which the supervisor takes under its lock, until the test lets it go.
// So a call that waits on the supervisor never returns, however slow the machine, and the timeout only ends the test.
func TestTheFrontAnswersDuringALoad(t *testing.T) {
	const never = 10 * time.Second
	loading, held := make(chan struct{}), make(chan struct{})
	begun, letGo := sync.OnceFunc(func() { close(loading) }), sync.OnceFunc(func() { close(held) })
	l := timingLock(t)
	s := l.setup(nil)
	s.pressure = func() (models.Pressure, error) {
		begun()
		<-held
		return models.PressureNormal, nil
	}
	f, ts := newFront(t, time.Hour, s)
	t.Cleanup(letGo) // before newFront's own cleanups, which wait for the load
	get(t, ts, "POST", "/tack/start", key)
	select {
	case <-loading:
	case <-time.After(never):
		t.Fatal("the load did not begin")
	}
	answers := func(what, want string, call func() (string, error)) {
		t.Helper()
		type answer struct {
			got string
			err error
		}
		done := make(chan answer, 1)
		go func() {
			got, err := call()
			done <- answer{got, err}
		}()
		select {
		case a := <-done:
			if a.err != nil || !strings.Contains(a.got, want) {
				t.Fatalf("%s: %q, %v; want %s", what, a.got, a.err, want)
			}
		case <-time.After(never):
			t.Fatalf("%s did not answer while the supervisor was held", what)
		}
	}
	route := func(method, path string) func() (string, error) {
		return func() (string, error) {
			_, body, err := request(ts, method, path, key)
			return body, err
		}
	}
	answers("the status route during the load", "loading", route("GET", "/tack/status"))
	answers("a start during the load", "loading", route("POST", "/tack/start"))
	answers("a model request during the load", "loading", route("GET", "/v1/models"))
	answers("the idle tick during the load", "loading", func() (string, error) {
		f.Tick(context.Background())
		return string(f.Status().State), nil
	})
	stopped := make(chan error, 1)
	go func() { stopped <- f.Stop() }()
	waitState(t, f, Idle) // the stop has said so, and goes on to wait for the supervisor
	answers("the status route during the stop", "idle", route("GET", "/tack/status"))
	select {
	case err := <-stopped:
		t.Fatalf("the stop returned (%v) with the load still held; it should wait for it", err)
	default:
	}
	letGo()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * never): // a child that ignores SIGTERM is killed after 10 s
		t.Fatal("the stop did not return once the load ended")
	}
	if n := len(l.loaders()); n != 0 {
		t.Fatalf("loaders after the stop: %d; want none", n)
	}
}

// TestAStaleCrashLeavesANewLoadHeld: two requests can each find the child gone. If the first resets the front and a
// start begins a new load before the second acts, the second must leave that load alone: still loading, the lock still
// held, so a timed run cannot start into it (#271's failure). The two requests' crash handling is driven in that order.
func TestAStaleCrashLeavesANewLoadHeld(t *testing.T) {
	l := timingLock(t)
	f, ts := newFront(t, time.Hour, l.setup(nil))
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	f.mu.Lock()
	p, gen := f.proxy, f.loadGen // what both requests read before finding the child gone
	f.mu.Unlock()
	if err := f.sup.Stop(); err != nil { // the child goes away
		t.Fatal(err)
	}
	f.crashed(p, gen) // the first request
	if st := f.Status(); st.State != Idle || len(l.loaders()) != 0 {
		t.Fatalf("after the first request's reset: %+v, loaders %d; want idle and released", st, len(l.loaders()))
	}
	t.Setenv("TACK_FAKE_GOINFER_LOAD_SLEEP", "3s") // the new load stays under way while the second request acts
	if st := f.Start(); st.State != Loading || len(l.loaders()) != 1 {
		t.Fatalf("the new start: %+v, loaders %d; want loading and held", st, len(l.loaders()))
	}
	f.crashed(p, gen) // the second request, late
	if st := f.Status(); st.State != Loading {
		t.Fatalf("after the late reset: %+v; want the new load left loading", st)
	}
	if n := len(l.loaders()); n != 1 {
		t.Fatalf("loaders after the late reset: %d; want the new load's hold kept", n)
	}
	if _, err := l.tryTimed(); err == nil {
		t.Fatal("a timed run took the lock during the new load")
	}
}

// TestALateCrashActsOnlyOnItsOwnLoad: each of the two things crashed checks, alone. In TestAStaleCrashLeavesANewLoadHeld
// both have changed, so either would do there.
func TestALateCrashActsOnlyOnItsOwnLoad(t *testing.T) {
	ready := func(t *testing.T) (f *Front, l lockFile, run *atomic.Bool, p http.Handler, gen uint64) {
		l, run = timingLock(t), new(atomic.Bool)
		s := l.setup(nil)
		s.check = timedRunCheck(l, run)
		f, ts := newFront(t, time.Hour, s)
		get(t, ts, "POST", "/tack/start", key)
		waitState(t, f, Ready)
		f.mu.Lock()
		defer f.mu.Unlock()
		return f, l, run, f.proxy, f.loadGen
	}
	t.Run("an older load", func(t *testing.T) {
		f, l, _, p, gen := ready(t)
		f.crashed(p, gen-1)
		if st := f.Status(); st.State != Ready || len(l.loaders()) != 1 {
			t.Fatalf("%+v, loaders %d; want the latest load ready and held", st, len(l.loaders()))
		}
	})
	t.Run("a proxy already gone", func(t *testing.T) {
		f, _, run, p, gen := ready(t)
		run.Store(true) // a yield stops the model and says busy; no load has begun since
		f.Tick(context.Background())
		f.crashed(p, gen)
		if st := f.Status(); st.State != Busy {
			t.Fatalf("%+v; want it still busy, with the timed run", st)
		}
	})
}

// TestAStaleLoadLeavesANewerLoadAlone: a load whose Ensure returns after a yield stopped the model and a newer start
// began another load must not record itself. The newer load stays loading, keeps its stopping function, gets no proxy
// from the old load's endpoint, and keeps the hold. The old load's finish is driven after the newer start.
func TestAStaleLoadLeavesANewerLoadAlone(t *testing.T) {
	l := timingLock(t)
	var run atomic.Bool
	s := l.setup(nil)
	s.check = timedRunCheck(l, &run)
	f, ts := newFront(t, time.Hour, s)
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	f.mu.Lock()
	old := f.loadGen // the load whose Ensure is about to return
	f.mu.Unlock()
	base, childKey := f.sup.Endpoint()
	run.Store(true) // a yield stops the model
	f.Tick(context.Background())
	run.Store(false)
	t.Setenv("TACK_FAKE_GOINFER_LOAD_SLEEP", "3s") // the newer load stays under way
	if st := f.Start(); st.State != Loading || len(l.loaders()) != 1 {
		t.Fatalf("the newer start: %+v, loaders %d; want loading and held", st, len(l.loaders()))
	}
	f.finishLoad(old, nil, true, models.Plan{ContextWindow: 16384}, base, childKey) // the old load, late
	f.mu.Lock()
	st, stopping, proxy := f.st, f.stopping, f.proxy
	f.mu.Unlock()
	if st.State != Loading || stopping == nil || proxy != nil {
		t.Fatalf("after the stale finish: state %+v, stopping set %v, proxy %v; want the newer load untouched", st, stopping != nil, proxy)
	}
	if n := len(l.loaders()); n != 1 {
		t.Fatalf("loaders after the stale finish: %d; want the newer load's hold kept", n)
	}
	f.finishLoad(old, errors.New("the old load failed"), false, models.Plan{}, "", "") // nor may a stale failure
	if st := f.Status(); st.State != Loading || len(l.loaders()) != 1 {
		t.Fatalf("after a stale failure: %+v, loaders %d; want the newer load untouched", st, len(l.loaders()))
	}
}

// TestAChildThatDiesWhileReadyIsReleasedByTheTick: with no request coming to find it, a child that went away while the
// model was ready is found by the idle tick, which says idle and ends the hold.
func TestAChildThatDiesWhileReadyIsReleasedByTheTick(t *testing.T) {
	l := timingLock(t)
	f, ts := newFront(t, time.Hour, l.setup(nil))
	get(t, ts, "POST", "/tack/start", key)
	waitState(t, f, Ready)
	if err := f.sup.Stop(); err != nil { // the child goes away
		t.Fatal(err)
	}
	f.Tick(context.Background())
	if st := f.Status(); st.State != Idle || len(l.loaders()) != 0 {
		t.Fatalf("after the tick: %+v, loaders %d; want idle and released", st, len(l.loaders()))
	}
	l.timed()()
}
