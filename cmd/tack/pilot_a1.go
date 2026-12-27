package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/townsendmerino/tack/internal/eval"
	"github.com/townsendmerino/tack/internal/eval/pilot"
	"github.com/townsendmerino/tack/tools/gate"
)

// A1 runs tack on the Mac, in its sandbox, against the pilot's server on nobara (pilot pre-registration, amendment 9).
// The Mac's job starts `tack eval pilot-serve` on nobara over ssh and reaches the server through an ssh port forward
// over the tailnet. The capture runs on the Mac, so each request's client-side time can be set beside goinfer's own.

// endpoint is pilot-serve's first line on stdout.
type endpoint struct {
	Port       int    `json:"port"`
	Key        string `json:"key"`
	DecodePath string `json:"decode_path"`
	Fit        string `json:"fit"`
}

// pilotServeCmd is `tack eval pilot-serve` (run on nobara by an A1 job, over ssh). It starts the pilot's server under
// the machine's timing lock (startPilotServer), prints its endpoint as one JSON line, then streams the server's log to
// stdout until stdin closes, when it stops the server and copies its log into -out.
func pilotServeCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("eval pilot-serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	serve := fs.String("goinfer-serve", "", "the goinfer-serve binary")
	modelPath := fs.String("model-path", "", "the checkpoint, from ~/models")
	ctxN := fs.Int("ctx", 32768, "the served context")
	out := fs.String("out", "", "where the server's log is copied when it stops")
	rev := fs.String("tack-rev", "", "the tack commit this binary must have been built from")
	var opts serveOptionList
	fs.Var(&opts, "serve-option", serveOptionUsage)
	if err := fs.Parse(args); err != nil || *serve == "" || *modelPath == "" || *out == "" {
		fmt.Fprintln(stderr, "usage: tack eval pilot-serve -goinfer-serve BIN -model-path FILE -ctx N -out DIR -tack-rev REV [-serve-option NAME]")
		return exitUsage
	}
	if _, err := eval.Revision(*rev); err != nil {
		fmt.Fprintln(stderr, "tack eval pilot-serve:", err)
		return exitError
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ps, err := startPilotServer(ctx, *serve, *modelPath, *ctxN, *out, opts, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "tack eval pilot-serve:", err)
		if _, ok := errors.AsType[voidError](err); ok {
			return exitError
		}
		if errors.Is(err, eval.ErrHeld) {
			return exitHeld
		}
		return exitError
	}
	defer ps.stop()
	port, err := urlPort(ps.url)
	if err != nil {
		fmt.Fprintln(stderr, "tack eval pilot-serve:", err)
		return exitError
	}
	b, _ := json.Marshal(endpoint{Port: port, Key: ps.key, DecodePath: ps.plan.DecodePath, Fit: ps.plan.FitLine})
	fmt.Fprintf(stdout, "%s\n", b)
	stdinClosed := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(stdinClosed) }()
	followLog(ctx, ps.serveLog, stdout, stdinClosed)
	return exitOK
}

// followLog copies path to w as it grows, until done closes or ctx ends, then copies what is left.
func followLog(ctx context.Context, path string, w io.Writer, done <-chan struct{}) {
	var off int64
	copyNew := func() {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			return
		}
		n, _ := io.Copy(w, f)
		off += n
	}
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		copyNew()
		select {
		case <-done:
			copyNew()
			return
		case <-ctx.Done():
			copyNew()
			return
		case <-t.C:
		}
	}
}

func urlPort(u string) (int, error) {
	_, p, err := net.SplitHostPort(u[len("http://"):])
	if err != nil {
		return 0, fmt.Errorf("server url %q: %w", u, err)
	}
	return strconv.Atoi(p)
}

// remote is how the Mac reaches nobara for A1: the host and the paths there.
type remote struct {
	host, tack, serve, modelPath, out, rev string
	ctxN                                   int
	options                                serveOptionList // goinfer-serve options, passed to pilot-serve
	settings                               settingList     // [run] settings on in every arm
	compare                                settingList     // [run] settings on in arm B (and C); none runs one arm
	then                                   settingList     // [run] settings on in a third arm C only, B's plus these
	reps                                   int             // runs per arm per task; 0 means once for one arm, 3 for two
	cellCheck                              bool            // run the cell check once against the loaded server, and stop
	allowBattery                           bool            // the owner's override: a cell that starts on battery is not void (cellVoid)
	screen                                 bool            // the P1 screen: A0, opencode, beside one tack arm, once each per task
	opencode                               string          // the screen's A0: opencode's binary, run here against the forwarded server
	noTitle                                bool            // the screen's A0: opencode's title agent off (-title=false)
	resume                                 bool            // skip completed runs in -out/results.jsonl at the same cell_key
}

// serveCmdArgs is the remote command that starts pilot-serve for r.
func (r remote) serveCmdArgs() []string {
	a := []string{r.tack, "eval", "pilot-serve", "-goinfer-serve", r.serve, "-model-path", r.modelPath,
		"-ctx", strconv.Itoa(r.ctxN), "-out", r.out, "-tack-rev", r.rev}
	for _, o := range r.options {
		a = append(a, "-serve-option", o)
	}
	return a
}

// withRemoteServer holds this Mac's timing lock and runs fn against the pilot's server on r.host: pilot-serve over one
// ssh connection, its port forwarded to a loopback port here over another. The server's log is mirrored into
// out/goinfer-serve.log as it is written, and the capture records every request here, with its client-side timing.
func withRemoteServer(r remote, out string, log io.Writer, fn func(pilot.Server, string, *pilot.Capture) error) error {
	lockPath, err := eval.TimingLockPath()
	if err != nil {
		return err
	}
	lock, err := eval.AcquireTimingLock(lockPath, "tack eval pilot -a1")
	if err != nil {
		return fmt.Errorf("%w: %v", eval.ErrHeld, err)
	}
	defer lock.Release()
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	serveLog := filepath.Join(out, "goinfer-serve.log")
	mirror, err := os.Create(serveLog)
	if err != nil {
		return err
	}
	defer mirror.Close()
	srv := exec.Command("ssh", append([]string{"-o", "BatchMode=yes", r.host}, r.serveCmdArgs()...)...)
	stdin, err := srv.StdinPipe()
	if err != nil {
		return err
	}
	srvOut, err := srv.StdoutPipe()
	if err != nil {
		return err
	}
	srv.Stderr = log
	t0 := time.Now()
	if err := srv.Start(); err != nil {
		return fmt.Errorf("ssh %s pilot-serve: %w", r.host, err)
	}
	defer func() {
		stdin.Close() // pilot-serve stops its server and copies its log
		done := make(chan error, 1)
		go func() { done <- srv.Wait() }()
		select {
		case <-done:
		case <-time.After(2 * time.Minute):
			_ = srv.Process.Kill()
		}
	}()
	br := bufio.NewReader(srvOut)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("pilot-serve on %s gave no endpoint (see its stderr above): %w", r.host, err)
	}
	var ep endpoint
	if err := json.Unmarshal(line, &ep); err != nil || ep.Port == 0 {
		return fmt.Errorf("pilot-serve on %s: endpoint %q: %v", r.host, line, err)
	}
	go func() { _, _ = io.Copy(mirror, br) }()
	logf(log, "pilot a1: server on %s up in %s, decode path %q; %s", r.host, time.Since(t0).Round(time.Second), ep.DecodePath, ep.Fit)
	local, err := freePort()
	if err != nil {
		return err
	}
	fwd := forwardCmd(r.host, local, ep.Port)
	fwd.Stderr = log
	if err := fwd.Start(); err != nil {
		return fmt.Errorf("ssh port forward: %w", err)
	}
	defer func() { _ = fwd.Process.Kill(); _ = fwd.Wait() }()
	url := fmt.Sprintf("http://127.0.0.1:%d", local)
	if err := waitListening(fmt.Sprintf("127.0.0.1:%d", local), 30*time.Second); err != nil {
		return fmt.Errorf("the forward to %s never opened: %w", r.host, err)
	}
	capture, err := pilot.StartCapture(url)
	if err != nil {
		return err
	}
	defer capture.Close()
	logf(log, "pilot a1: requests are recorded raw through %s, forwarded to %s; sampling %v", capture.URL, r.host, pilot.Sampling)
	return fn(pilot.Server{BaseURL: capture.URL, APIKey: ep.Key, Model: "qwen", Context: r.ctxN, Direct: url, Fit: ep.Fit}, serveLog, capture)
}

// forwardCmd is the ssh port forward from local on this machine to port on host's loopback. ControlPath=none gives it
// a connection of its own: through a shared one (ControlMaster in the owner's ssh config) the master owns the forward,
// which then keeps listening after this ssh is killed.
func forwardCmd(host string, local, port int) *exec.Cmd {
	return exec.Command("ssh", "-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes", "-o", "ControlPath=none", "-N",
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", local, port), host)
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func waitListening(addr string, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			c.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// a1Cmd is `tack eval pilot -a1`: tack's arm alone over the tasks, on this Mac against the server on -remote-host.
func a1Cmd(ctx context.Context, ts []pilot.Task, mirrors, out string, capD time.Duration, tackRev string, r remote, stdout, stderr io.Writer) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "tack eval pilot:", err)
		return exitError
	}
	arms, reps, cells, err := r.arms()
	if err != nil {
		fmt.Fprintln(stderr, "tack eval pilot:", err)
		return exitUsage
	}
	err = withRemoteServer(r, out, stderr, func(srv pilot.Server, serveLog string, capture *pilot.Capture) error {
		if r.cellCheck {
			state, void := hostCell(r.host, r.allowBattery)(ctx)
			fmt.Fprintf(stdout, "cell: %s\nvoid: %q\nfit: %s\n", state, void, srv.Fit)
			return nil
		}
		o := pilot.Options{Capture: capture, Tasks: ts, Mirrors: mirrors, A1: self,
			Server: srv, ServeLog: serveLog, Out: out, Cap: capD, Log: stderr, CountTokens: counter(srv), TackRev: tackRev,
			ServerOptions:  r.options,
			ServerIdentity: r.host + "|" + filepath.Clean(r.tack) + "|" + filepath.Clean(r.serve) + "|" + filepath.Clean(r.modelPath),
			Resume:         r.resume}
		o.A1Arms, o.A1Reps = arms, reps
		if r.screen {
			o.Screen, o.Opencode, o.A0 = true, r.opencode, pilot.Arm{Name: "A0", NoTitle: r.noTitle}
		}
		if cells {
			o.Cell = hostCell(r.host, r.allowBattery)
		}
		return pilot.RunPilot(ctx, o)
	})
	if err != nil {
		fmt.Fprintln(stderr, "tack eval pilot:", err)
		if errors.Is(err, eval.ErrHeld) {
			return exitHeld
		}
		fmt.Fprintln(stdout, gate.Verdict(gate.Inconclusive, "eval pilot -a1: "+err.Error()))
		return exitError
	}
	return exitOK
}

// arms is the job r asks for: with -screen, A1 with the -setting list once per task beside opencode's A0 (Options.Screen);
// with -compare-setting, arms A and B, B with those settings added to A's, reps each per task
// in A B B A order (3 for 0: A B B A A B), and with -then-setting a third arm C, B's settings plus those, in
// A B C C B A order (calibration §18); else, with -setting or -reps, one arm A1 with the settings, reps times per
// task (a mechanism check, calibration §12.9); else nil, A1 as registered, once per task. cells reports whether each run
// waits for a clean cell check, as every C6 run does.
func (r remote) arms() (arms []pilot.Arm, reps int, cells bool, err error) {
	switch {
	case r.screen && r.opencode == "":
		return nil, 0, false, errors.New("-screen needs -opencode: its A0 is opencode")
	case r.screen && (len(r.compare) > 0 || len(r.then) > 0 || r.reps != 0):
		return nil, 0, false, errors.New("-screen runs one tack arm once per task: no -compare-setting, -then-setting or -reps")
	case r.screen:
		return []pilot.Arm{{Name: "A1", Settings: []string(r.settings)}}, 0, true, nil
	case r.reps < 0:
		return nil, 0, false, errors.New("-reps is runs per arm per task, 0 or more")
	case len(r.compare) > 0:
		for _, c := range r.compare {
			switch {
			case !pilot.RunSettings[c]:
				return nil, 0, false, fmt.Errorf("-compare-setting %q is not one an arm may switch on; allowed: %s", c, settingNames())
			case slices.Contains(r.settings, c):
				return nil, 0, false, fmt.Errorf("%q is both a -setting and a -compare-setting: the arms would not differ by it", c)
			}
		}
		for i, c := range r.then {
			switch {
			case slices.Contains(r.then[:i], c):
				return nil, 0, false, fmt.Errorf("-then-setting %q is given twice", c)
			case !pilot.RunSettings[c]:
				return nil, 0, false, fmt.Errorf("-then-setting %q is not one an arm may switch on; allowed: %s", c, settingNames())
			case slices.Contains(r.settings, c) || slices.Contains(r.compare, c):
				return nil, 0, false, fmt.Errorf("%q is a -then-setting and already on in arm B: C would not differ from B by it", c)
			}
		}
		base := []string(r.settings)
		b := append(slices.Clone(base), r.compare...)
		arms := []pilot.Arm{{Name: "A", Settings: base}, {Name: "B", Settings: b}}
		if len(r.then) > 0 {
			arms = append(arms, pilot.Arm{Name: "C", Settings: append(slices.Clone(b), r.then...)})
		}
		return arms, r.reps, true, nil
	case len(r.then) > 0:
		return nil, 0, false, errors.New("-then-setting makes a third arm, and needs -compare-setting for the second")
	case len(r.settings) > 0 || r.reps > 0:
		return []pilot.Arm{{Name: "A1", Settings: []string(r.settings)}}, r.reps, true, nil
	}
	return nil, 0, false, nil
}

// hostCell is an A/B job's cell check (owner, 2026-10-19; e1-calibration-preregistration-2026-10-18.md §12.2). host
// does the timed work, with the model already loaded: a 1-minute load over half its cores, or less than cellMinFreeGB
// of available memory, voids the cell. So does this Mac on battery, unless allowBattery, the owner's override
// (calibration §14.3), lets the cell run with its power recorded. The Mac only drives the runs: its load is recorded,
// never voids.
func hostCell(host string, allowBattery bool) func(context.Context) (state, void string) {
	return func(ctx context.Context) (string, string) {
		out, err := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", host,
			"nproc; cut -d' ' -f1 /proc/loadavg; awk '/^MemAvailable:/{print $2}' /proc/meminfo").Output()
		mac, _ := exec.CommandContext(ctx, "sysctl", "-n", "vm.loadavg").Output()
		power := pilot.PowerSource()
		var cores, kb int
		var load float64
		if err == nil {
			_, err = fmt.Sscan(string(out), &cores, &load, &kb)
		}
		avail := float64(kb) / (1 << 20)
		state := fmt.Sprintf("%s load %.2f of %d cores, %.1f GB available with the model loaded; Mac load %s, power %s",
			host, load, cores, avail, strings.Trim(strings.TrimSpace(string(mac)), "{} "), power)
		return state, cellVoid(err, cores, load, avail, power, allowBattery)
	}
}

// cellMinFreeGB is the headroom a cell needs on the host with the model loaded. The loaded model's own memory is already
// out of what the host reports available, so it is not counted again (e1-calibration-preregistration-2026-10-18.md §12.5).
const cellMinFreeGB = 2

// cellVoid is hostCell's rule on what it read: why the cell is void, or "".
func cellVoid(readErr error, cores int, load, availGB float64, power string, allowBattery bool) string {
	switch {
	case readErr != nil:
		return "could not read the host's load: " + readErr.Error()
	case load > float64(cores)/2:
		return fmt.Sprintf("heavy load: %.2f over half of %d cores", load, cores)
	case availGB < cellMinFreeGB:
		return fmt.Sprintf("heavy load: %.1f GB available with the model loaded, under %d", availGB, cellMinFreeGB)
	case power == "battery" && !allowBattery:
		return "this Mac is on battery"
	}
	return ""

}
