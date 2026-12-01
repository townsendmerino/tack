// Package serve is `tack serve`, the on-demand model server on the box with the GPU (DESIGN §8.2). systemd starts it
// through a socket unit when the first connection arrives (or the daemon on the Mac starts it over ssh). It runs
// goinfer-serve as a supervised child on loopback (internal/models, with admission) and stands in front of it:
//
//   - the first request starts the child and loads the model, unless goinfer's timing lock is held: nothing of tack's
//     runs beside a timed run, so the start is refused and the box reported busy;
//   - while a model is loading or loaded, tack serve holds the timing lock shared, as a loader, so a timed run queues
//     behind it instead of starting into its load; the hold ends once the model and the child have stopped;
//   - requests are answered 503 while the model loads, and GET /tack/status says how it stands, so a client can show
//     "loading model on nobara";
//   - once ready, /v1/ is proxied to the child under the child's own key;
//   - after the idle timeout the model unloads and the child exits, and then so does tack serve, freeing the GPU until
//     the next connection.
//
// Every route needs the bearer key (x-api-key, or Authorization: Bearer).
package serve

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/townsendmerino/tack/internal/models"
)

// State is how the model stands.
type State string

const (
	Idle    State = "idle"    // no child: the next request starts one
	Loading State = "loading" // the child is starting or loading the model
	Ready   State = "ready"   // requests are proxied
	Busy    State = "busy"    // a timed run holds goinfer's timing lock; nothing was started
	Failed  State = "failed"  // the last start failed; the next request tries again
)

// Status is GET /tack/status's answer, and POST /tack/start's.
type Status struct {
	State   State  `json:"state"`
	Message string `json:"message,omitempty"`
	Model   string `json:"model,omitempty"`
	Window  int    `json:"window,omitempty"`
}

// Options configures a Front.
type Options struct {
	// Child is the goinfer-serve to run. Its IdleUnload and IdleExit are the serve idle timeout: the model unloads and
	// the child exits together.
	Child models.ChildConfig
	// Key is the bearer key every client presents.
	Key string
	// CheckLock reports goinfer's timing lock: a *LockHeldError naming the holder when a timed run holds it, any other
	// error when the lock cannot be read.
	CheckLock func() error
	// HoldLock takes goinfer's timing lock shared, as a loader, and returns its release. The front holds it from a start
	// until no model is loading or loaded and the child has stopped. Its errors are CheckLock's.
	HoldLock func() (release func() error, err error)
	// LoadTimeout bounds a start and load; 0 means 10 minutes.
	LoadTimeout time.Duration
	// Log is told of starts, refusals, loads and unloads; nil discards.
	Log io.Writer
}

// LockHeldError is CheckLock's and HoldLock's error when a timed run holds goinfer's timing lock; only it is reported
// as one. Any other error is a fault: from CheckLock, the front is busy naming it (a lock it cannot read cannot show
// that no timed run holds it); from HoldLock, the start fails, and the next request tries again.
type LockHeldError struct{ Err error }

func (e *LockHeldError) Error() string { return e.Err.Error() }
func (e *LockHeldError) Unwrap() error { return e.Err }

// Front stands in front of the supervised child. Its methods are safe for concurrent use.
type Front struct {
	o   Options
	sup *models.Supervisor
	now func() time.Time

	mu        sync.Mutex
	st        Status
	active    time.Time // the last request, or the start
	proxy     http.Handler
	stopping  context.CancelFunc // cancels a load in progress
	loadGen   uint64             // the latest load's number, counted by Start; a load acts only while it is the latest
	release   func() error       // ends the shared hold of the timing lock; nil when none is held
	lockFault string             // the last fault reading the timing lock, logged once; "" while it reads
}

// New returns a front with nothing started.
func New(o Options) (*Front, error) {
	if o.Key == "" || o.CheckLock == nil || o.HoldLock == nil {
		return nil, fmt.Errorf("serve: a key, a timing-lock check and a timing-lock hold are required")
	}
	if o.LoadTimeout == 0 {
		o.LoadTimeout = 10 * time.Minute
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	sup, err := models.NewSupervisor(o.Child)
	if err != nil {
		return nil, err
	}
	now := o.Child.Now
	if now == nil {
		now = time.Now
	}
	return &Front{o: o, sup: sup, now: now, st: Status{State: Idle}, active: now()}, nil
}

// Status is how the model stands now.
func (f *Front) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

// Start starts the child and its load in the background, unless it is loading or ready already, and returns the status:
// busy, without starting anything, when a timed run holds goinfer's timing lock.
func (f *Front) Start() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = f.now()
	if f.st.State == Loading || f.st.State == Ready {
		return f.st
	}
	if err := f.o.CheckLock(); err != nil {
		return f.refuseLocked(err, true)
	}
	if f.release == nil {
		release, err := f.o.HoldLock()
		if err != nil {
			return f.refuseLocked(err, false)
		}
		f.release = release
		fmt.Fprintln(f.o.Log, "tack serve: holding the timing lock shared")
	}
	f.st = Status{State: Loading, Message: "loading model " + f.o.Child.Model, Model: f.o.Child.Model}
	fmt.Fprintln(f.o.Log, "tack serve:", f.st.Message)
	ctx, cancel := context.WithTimeout(context.Background(), f.o.LoadTimeout)
	f.stopping = cancel
	f.loadGen++
	go f.load(ctx, cancel, f.loadGen)
	return f.st
}

// refuseLocked is a start the timing lock stopped. A check that fails, a timed run holding the lock or a fault reading
// it, is busy (busyMessage); a hold that fails is busy for a timed run and failed for a fault, such as a record it
// cannot write, which the next request tries again. f.mu is held.
func (f *Front) refuseLocked(err error, checking bool) Status {
	if _, held := errors.AsType[*LockHeldError](err); held || checking {
		f.st = Status{State: Busy, Message: busyMessage(err)}
	} else {
		f.st = Status{State: Failed, Message: "goinfer's timing lock: " + err.Error(), Model: f.o.Child.Model}
	}
	fmt.Fprintln(f.o.Log, "tack serve: not starting:", f.st.Message)
	return f.st
}

// busyMessage says why the timing lock keeps the front busy: a timed run holds it, or it cannot be read, and then
// nothing of tack's runs, since nothing says no timed run holds it.
func busyMessage(err error) string {
	if _, held := errors.AsType[*LockHeldError](err); held {
		return "busy: a timed run holds goinfer's timing lock (" + err.Error() + ")"
	}
	return "busy: goinfer's timing lock cannot be read, so nothing of tack's runs (" + err.Error() + ")"
}

func (f *Front) load(ctx context.Context, cancel context.CancelFunc, gen uint64) {
	defer cancel()
	_, err := f.sup.Ensure(ctx)
	// The supervisor is read before f.mu is taken: its lock can be held for minutes (a load, an unload), and f.mu is
	// what every status request and every handler waits on.
	child, _ := f.sup.Running()
	plan, _ := f.sup.Plan()
	base, key := f.sup.Endpoint()
	f.finishLoad(gen, err, child, plan, base, key)
}

// finishLoad records how load gen ended: failed, or ready behind a proxy to base under key. It acts only if gen is
// still the front's latest load. A load overtaken by a stop, a yield or a newer start returns without touching the
// state, the stopping function, the proxy or the hold, which belong to whatever came after it.
func (f *Front) finishLoad(gen uint64, err error, child bool, plan models.Plan, base, key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if gen != f.loadGen || f.st.State != Loading {
		return
	}
	f.stopping = nil
	if err != nil {
		f.st = Status{State: Failed, Message: err.Error(), Model: f.o.Child.Model}
		fmt.Fprintln(f.o.Log, "tack serve: the load failed:", err)
		f.settleHoldLocked(child)
		return
	}
	target, _ := url.Parse(base)
	f.proxy = &httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Header.Del("Authorization")
		r.Out.Header.Set("x-api-key", key) // the child's own key, never the client's
	}}
	f.st = Status{State: Ready, Model: f.o.Child.Model, Window: plan.ContextWindow}
	fmt.Fprintf(f.o.Log, "tack serve: ready: %s, window %d, decode path %q\n", f.o.Child.Model, plan.ContextWindow, plan.DecodePath)
}

// Tick applies the idle rules (models.Supervisor.Tick): after the idle timeout without a request the model unloads
// and the child exits. It reports whether tack serve itself may exit now: no child, and idle that long.
func (f *Front) Tick(ctx context.Context) (exit bool) {
	if f.yield() { // a timed run holds the box: nothing of tack's stays on it
		return f.now().Sub(f.activeAt()) >= f.o.Child.IdleUnload
	}
	f.mu.Lock()
	loading := f.st.State == Loading
	f.mu.Unlock()
	if loading {
		return false
	}
	if err := f.sup.Tick(ctx); err != nil {
		fmt.Fprintln(f.o.Log, "tack serve: idle rules:", err)
	}
	child, _ := f.sup.Running()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.st.State == Ready && !child {
		f.st, f.proxy = Status{State: Idle, Message: "unloaded after " + f.o.Child.IdleUnload.String() + " idle"}, nil
		fmt.Fprintln(f.o.Log, "tack serve:", f.st.Message)
	}
	f.settleHoldLocked(child)
	return f.st.State != Loading && f.st.State != Ready && !child && f.now().Sub(f.active) >= f.o.Child.IdleUnload
}

// Stop ends the child and any load in progress.
func (f *Front) Stop() error {
	f.mu.Lock()
	if f.stopping != nil {
		f.stopping()
	}
	f.st, f.proxy = Status{State: Idle}, nil
	f.mu.Unlock()
	err := f.sup.Stop()
	child, _ := f.sup.Running()
	f.mu.Lock()
	f.settleHoldLocked(child)
	f.mu.Unlock()
	return err
}

// Handler is the front's HTTP handler: /tack/status, /tack/start, and /v1/ proxied once ready.
func (f *Front) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tack/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, f.Status()) })
	mux.HandleFunc("POST /tack/start", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, f.Start()) })
	mux.HandleFunc("/v1/", f.serveAPI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.authorized(r) {
			writeError(w, http.StatusUnauthorized, "authentication_error", "missing or invalid API key")
			return
		}
		// A timed run holds the box: /tack/status and /tack/start answer busy, as their status, and a model request is
		// refused.
		if f.yield() && strings.HasPrefix(r.URL.Path, "/v1/") {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusServiceUnavailable, "overloaded_error", "tack serve: "+f.Status().Message)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// serveAPI proxies a model request once the model is ready. Before that it starts the child (the first connection
// starts the server, DESIGN §8.2) and answers 503 with the status, so the client retries.
func (f *Front) serveAPI(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.active = f.now()
	p, gen := f.proxy, f.loadGen
	f.mu.Unlock()
	if p != nil {
		if child, _ := f.sup.Running(); child {
			f.sup.Touch()
			// A request is use until it ends: a stream longer than the idle timeout must not leave the model idle by the
			// clock as it finishes. Deferred, since a client that hangs up ends the proxy with http.ErrAbortHandler.
			defer func() {
				f.sup.Touch()
				f.mu.Lock()
				f.active = f.now()
				f.mu.Unlock()
			}()
			p.ServeHTTP(w, r)
			return
		}
		f.crashed(p, gen) // the child went away: start again
	}
	st := f.Start()
	w.Header().Set("Retry-After", "2")
	writeError(w, http.StatusServiceUnavailable, "overloaded_error", fmt.Sprintf("tack serve: %s: %s", st.State, st.Message))
}

// crashed resets the front after a request found the child gone while p, from load gen, was its proxy, and ends the
// hold. It acts only if that load is still the latest and p still the proxy: by the time it runs, another request may
// have seen the same crash and started a new load, whose state and hold must stay.
func (f *Front) crashed(p http.Handler, gen uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if gen != f.loadGen || f.proxy != p {
		return
	}
	f.st, f.proxy = Status{State: Idle}, nil
	f.settleHoldLocked(false)
}

func (f *Front) authorized(r *http.Request) bool {
	got := r.Header.Get("x-api-key")
	if got == "" {
		got, _ = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(f.o.Key)) == 1
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError answers in the shape goinfer and the Anthropic API use, which tack's goinfer client reads.
func writeError(w http.ResponseWriter, code int, typ, msg string) {
	writeJSON(w, code, map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": msg}})
}

// Serve answers on ln until ctx ends or the front has been idle with no child for the idle timeout, ticking its idle
// rules every tick. Then it stops the child and returns; under socket activation systemd keeps the socket and starts
// tack serve again at the next connection.
func Serve(ctx context.Context, ln net.Listener, f *Front, tick time.Duration) error {
	srv := &http.Server{Handler: f.Handler(), ReadHeaderTimeout: 30 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	t := time.NewTicker(tick)
	defer t.Stop()
	var err error
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err = <-served:
			break loop
		case <-t.C:
			if f.Tick(ctx) {
				fmt.Fprintln(f.o.Log, "tack serve: idle; exiting")
				break loop
			}
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	if serr := f.Stop(); err == nil {
		err = serr
	}
	if err == http.ErrServerClosed {
		err = nil
	}
	return err
}

// yield checks goinfer's timing lock, as a start does (DESIGN §8.2, G6): while a timed run holds it, nothing of tack's
// may run beside it on the box. So a loaded or loading model is stopped, child and all, and the front says busy. It
// reports whether the lock is held. Every request and every tick calls it; a later start re-checks the lock, and
// loads again once it is free. A lock that cannot be read is yielded to as well, since it cannot say no timed run
// holds it: the front says busy with the fault's own reason, and logs the fault once each time it changes.
func (f *Front) yield() bool {
	err := f.o.CheckLock()
	f.mu.Lock()
	if err == nil {
		f.lockFault = ""
		f.mu.Unlock()
		return false
	}
	if _, held := errors.AsType[*LockHeldError](err); !held {
		if f.lockFault != err.Error() {
			f.lockFault = err.Error()
			fmt.Fprintln(f.o.Log, "tack serve: checking goinfer's timing lock:", err)
		}
	}
	if f.stopping != nil {
		f.stopping()
	}
	was := f.st.State
	f.st, f.proxy = Status{State: Busy, Message: busyMessage(err)}, nil
	f.mu.Unlock()
	if child, _ := f.sup.Running(); child || was == Loading || was == Ready {
		fmt.Fprintln(f.o.Log, "tack serve: stopping the model:", f.Status().Message)
		if err := f.sup.Stop(); err != nil {
			fmt.Fprintln(f.o.Log, "tack serve: stopping the child:", err)
		}
	}
	child, _ := f.sup.Running()
	f.mu.Lock()
	f.settleHoldLocked(child)
	f.mu.Unlock()
	return true
}

// settleHoldLocked ends the shared hold of the timing lock once no model is loading or loaded and the child has
// stopped, so a timed run waiting for it starts on a box tack has left. A start in between keeps the hold for its own
// load. child is whether the child was running, read by the caller before it took f.mu: the supervisor is never
// called under f.mu. A stale true keeps the hold until a later call; a stale false is safe, since a start in between
// has made the state Loading. f.mu is held.
func (f *Front) settleHoldLocked(child bool) {
	if f.release == nil || f.st.State == Loading || f.st.State == Ready || child {
		return
	}
	if err := f.release(); err != nil {
		fmt.Fprintln(f.o.Log, "tack serve: releasing the timing lock:", err)
	}
	f.release = nil
	fmt.Fprintln(f.o.Log, "tack serve: released the timing lock")
}

func (f *Front) activeAt() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}
