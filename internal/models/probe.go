package models

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/townsendmerino/tack/internal/config"
)

// Probe checks the named server in cfg as `tack doctor` reports it, and says what it found in one line. It starts and
// loads nothing unless load is set:
//   - a goinfer-remote or openai-compatible server must answer and serve its model; the line gives the window;
//   - an on-demand server is asked its state and never started: one that is not up, with a start command, is fine;
//   - a goinfer-child's binary must pass the version check and its model file must exist. With load, the child is
//     started and the model loaded, and the line is goinfer's own fit line and decode path; the child is stopped after.
//
// A load takes the machine's memory for as long as it lasts: it is the owner's choice, never the default, and the caller
// must first make sure no daemon is running, whose own child would hold the model too (`tack doctor -load` refuses then).
// The load's child runs from a directory of its own. Each probe is bounded by ProbeTimeout.
//
// pressure is the memory-pressure reading that refuses a load at warning or worse; nil means MemoryPressure.
func Probe(ctx context.Context, cfg *config.Config, name, stateDir string, load bool, hc *http.Client,
	pressure func() (Pressure, error)) (string, error) {
	s, ok := cfg.Servers[name]
	if !ok {
		return "", fmt.Errorf("no server %q", name)
	}
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout(s.Kind, load))
	defer cancel()
	switch s.Kind {
	case config.KindChild:
		return probeChild(ctx, s, stateDir, name, load, hc, pressure)
	case config.KindRemote, config.KindOpenAI:
		tok := ""
		if s.TokenFile != "" {
			var err error
			if tok, err = config.ReadToken(s.TokenFile); err != nil {
				return "", err
			}
		}
		if s.Kind == config.KindOpenAI {
			return probeRemote(ctx, NewOpenAI(name, s.URL, tok, s.Model, hc).WithFallbackWindow(s.Ctx))
		}
		if !s.OnDemand {
			return probeRemote(ctx, NewRemote(name, s.URL, tok, s.Model, hc).WithFallbackWindow(s.Ctx))
		}
		o := NewOnDemand(name, s.URL, tok, s.Model, s.Start, nil, hc)
		o.WithFallbackWindow(s.Ctx)
		st, err := o.call(ctx, http.MethodGet, "/tack/status")
		if se, ok := errors.AsType[*serveError](err); ok && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden) {
			return "", fmt.Errorf("%s refused the token (token_file must match tack serve's [serve] key_file): %w", name, err)
		}
		switch {
		case errors.Is(err, syscall.ECONNREFUSED) && len(s.Start) > 0: // nothing listens: not started yet, which its start command does
			return fmt.Sprintf("on demand, not running; starts at first use (%s); window unknown until it loads", strings.Join(s.Start, " ")), nil
		case errors.Is(err, syscall.ECONNREFUSED):
			return "", fmt.Errorf("on demand with no start command, and nothing answers at %s: %w", s.URL, err)
		case err != nil: // up but broken, the wrong URL, TLS, a timeout: not a server waiting to be started
			return "", fmt.Errorf("on demand: %s: %w", s.URL, err)
		case st.State == "ready":
			return probeRemote(ctx, o.Remote)
		case st.State == "idle" || st.State == "loading" || st.State == "busy":
			// Idle loads at first use; loading and busy are on their way to ready. None reports a window until ready.
			line, window := "on demand, "+st.State, "window unknown until it is ready"
			if st.State == "idle" {
				line, window = line+"; loads at first use", windowUnknown
			}
			if st.Message != "" {
				line += " (" + st.Message + ")"
			}
			return line + "; " + window, nil
		default:
			return "", fmt.Errorf("on demand, state %q: %s", st.State, st.Message)
		}
	}
	return "", fmt.Errorf("server %q has kind %q", name, s.Kind)
}

// ProbeTimeout bounds one server's probe: a model load (a goinfer-child under load) gets 10 minutes, every other probe,
// a load or not, 30 seconds.
func ProbeTimeout(kind string, load bool) time.Duration {
	if load && kind == config.KindChild {
		return 10 * time.Minute
	}
	return 30 * time.Second
}

func probeRemote(ctx context.Context, r *Remote) (string, error) {
	if _, err := r.Ensure(ctx); err != nil {
		return "", err
	}
	if w := r.Window(); w > 0 {
		if !r.WindowReported() {
			return fmt.Sprintf("serves %s, window %d tokens (configured ctx; server did not report one)", r.Model(), w), nil
		}
		return fmt.Sprintf("serves %s, window %d tokens", r.Model(), w), nil
	}
	return fmt.Sprintf("serves %s; window unknown: it does not report one", r.Model()), nil
}

func probeChild(ctx context.Context, s config.Server, stateDir, name string, load bool, hc *http.Client,
	pressure func() (Pressure, error)) (string, error) {
	if _, err := os.Stat(s.ModelPath); err != nil {
		return "", fmt.Errorf("model file: %w", err)
	}
	// Check the daemon's own directory first so `tack doctor` and `tack doctor -load` enforce the same socket budget
	// the daemon needs when starting the child.
	daemonDir := filepath.Join(stateDir, "goinfer", name)
	if err := checkAdminSocketPath(daemonDir); err != nil {
		return "", err
	}
	dir := daemonDir
	if load {
		// A load gets a directory of its own, so its pidfile, socket and stale-child sweep never touch the daemon's
		// child. When appending "-doctor" alone pushes admin.sock past 103 bytes, use a short 0700 temp directory
		// cleaned up after Stop.
		dir = daemonDir + "-doctor"
		if checkAdminSocketPath(dir) != nil {
			tmp, err := makeShortDoctorDir()
			if err != nil {
				return "", err
			}
			defer os.RemoveAll(tmp)
			dir = tmp
		}
	}
	sup, err := NewSupervisor(ChildConfig{Name: name, Binary: s.Binary, ModelPath: s.ModelPath, Model: s.Model, Ctx: s.Ctx, Args: s.Args,
		Dir: dir, IdleUnload: s.IdleUnload.Duration, IdleExit: s.IdleExit.Duration, HTTPClient: hc, Admission: true,
		AllowDevel: s.AllowDevel, Pressure: pressure})
	if err != nil {
		return "", err
	}
	if !load {
		sup.mu.Lock()
		err := sup.checkBinary(ctx)
		sup.mu.Unlock()
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s and %s are there; fit not checked (tack doctor -load loads it); %s", filepath.Base(sup.cfg.Binary),
			filepath.Base(s.ModelPath), windowUnknown), nil
	}
	defer sup.Stop()
	if _, err := sup.Ensure(ctx); err != nil {
		return "", err
	}
	p, _ := sup.Plan()
	return loadedLine(p), nil
}

func makeShortDoctorDir() (string, error) {
	if dir, err := os.MkdirTemp("/tmp", "tkdoc-"); err == nil {
		return dir, nil
	}
	return os.MkdirTemp("", "tkdoc-")
}

// loadedLine is a loaded child's probe line from its plan: goinfer's fit line, its decode path, and the window it
// reports, or "window unknown" when it reports none.
func loadedLine(p Plan) string {
	line := strings.TrimSpace(p.FitLine)
	if line == "" {
		line = "loaded; goinfer printed no fit line"
	}
	if p.DecodePath != "" {
		line += "; decode path " + p.DecodePath
	}
	if p.ContextWindow > 0 {
		return line + fmt.Sprintf("; window %d tokens", p.ContextWindow)
	}
	return line + "; window unknown: goinfer did not report one"
}

// windowUnknown is a probe line's window when the server is not loaded: the window is what it reports once it is.
const windowUnknown = "window unknown until it loads"
