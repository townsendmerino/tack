package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/townsendmerino/tack/internal/config"
	"github.com/townsendmerino/tack/internal/proto"
)

const clientVersion = "0.1.0"

// maxUnixSocketLen is Darwin's 104-byte sun_path limit minus NUL (DESIGN §9.1).
const maxUnixSocketLen = 103

// DialOptions configures how the FluidUI desktop client reaches tack's per-user daemon.
type DialOptions struct {
	ConfigPath string // optional -config override (empty uses ~/.config/tack/config.toml)
	StateDir   string // optional -state-dir override (for tack daemon --fake or tests)
	TackBinary string // optional path to tack/tackd binary for auto-spawn
	NoSpawn    bool   // refuse to auto-spawn when no daemon is running
}

// ResolvedEnv holds the loaded user configuration and resolved paths.
type ResolvedEnv struct {
	Config       *config.Config
	ConfigPath   string
	StateDir     string
	StartMode    proto.Mode
	ServerWindow int
}

// ResolveEnv loads ~/.config/tack/config.toml with daemon session defaults (ADR-013) when present, or falls back to
// platform defaults when -state-dir is supplied for a fake daemon.
func ResolveEnv(opts DialOptions) (ResolvedEnv, error) {
	var env ResolvedEnv
	env.StartMode = proto.ModePlan
	env.ServerWindow = 16384

	cfgPath := opts.ConfigPath
	if cfgPath == "" {
		if p, err := config.Path(); err == nil {
			cfgPath = p
		}
	}
	if cfgPath != "" {
		if abs, err := filepath.Abs(cfgPath); err == nil {
			cfgPath = abs
		}
	}
	env.ConfigPath = cfgPath

	if cfgPath != "" {
		cfg, err := config.LoadSession(cfgPath)
		if err == nil {
			env.Config = cfg
			if cfg.Session.Mode != "" && config.ValidMode(cfg.Session.Mode) {
				env.StartMode = proto.Mode(cfg.Session.Mode)
			}
			if srv, ok := cfg.Servers[cfg.Main]; ok && srv.Ctx > 0 {
				env.ServerWindow = srv.Ctx
			}
			if opts.StateDir == "" {
				env.StateDir = cfg.StateDir
			}
		} else if opts.ConfigPath != "" || !errors.Is(err, fs.ErrNotExist) {
			// Fail loudly on a malformed config.toml (CLAUDE.md: settings are config, failing loudly on a typo).
			if opts.StateDir == "" {
				return env, err
			}
		}
	}

	if opts.StateDir != "" {
		abs, err := filepath.Abs(opts.StateDir)
		if err != nil {
			return env, err
		}
		env.StateDir = abs
	}
	if env.StateDir == "" {
		sd, err := config.StateDir()
		if err != nil {
			return env, err
		}
		env.StateDir = sd
	}
	return env, nil
}

// ClientWorkspace resolves the workspace root for -workspace (or git root / current working directory).
func ClientWorkspace(flagWS string) (string, error) {
	dir := flagWS
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir = wd
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	if flagWS != "" {
		return abs, nil
	}
	// Walk up to enclosing .git directory or file (worktree) when no explicit -workspace was passed.
	for cur := abs; ; {
		if _, err := os.Stat(filepath.Join(cur, ".git")); err == nil {
			return cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		cur = parent
	}
}

// Conn is one JSON-RPC 2.0 Unix-socket connection to tackd.
type Conn struct {
	Init    proto.InitializeResult
	Warning string

	nc      net.Conn
	encMu   sync.Mutex
	enc     *json.Encoder
	nextID  atomic.Int64
	mu      sync.Mutex
	pending map[int64]chan proto.Response
	done    chan struct{}

	evMu    sync.RWMutex
	onEvent func(proto.SessionEventParams)
}

func (c *Conn) SetOnEvent(fn func(proto.SessionEventParams)) {
	c.evMu.Lock()
	c.onEvent = fn
	c.evMu.Unlock()
}

func (c *Conn) Done() <-chan struct{} { return c.done }

func (c *Conn) Close() error { return c.nc.Close() }

// Dial connects to stateDir/daemon.sock, auto-spawning `tack daemon run` if needed and permitted, and performs the
// privileged attended initialize handshake (DESIGN §9.2).
func Dial(env ResolvedEnv, opts DialOptions, onEvent func(proto.SessionEventParams)) (*Conn, error) {
	sockPath := filepath.Join(env.StateDir, "daemon.sock")
	if runtime.GOOS == "darwin" && len(sockPath) > maxUnixSocketLen {
		return nil, fmt.Errorf("socket path %q is %d bytes (macOS limit %d)", sockPath, len(sockPath), maxUnixSocketLen)
	}

	wait := 8 * time.Second
	if env.Config != nil && env.Config.Daemon.ShutdownGrace.Duration > 0 {
		wait = env.Config.Daemon.ShutdownGrace.Duration + 5*time.Second
	}

	var spawn func() error
	if !opts.NoSpawn && opts.StateDir == "" {
		spawn = func() error {
			return spawnDaemonDetached(env.ConfigPath, env.StateDir, opts.TackBinary)
		}
	}

	nc, err := connectSocket(sockPath, spawn, wait)
	if err != nil {
		return nil, err
	}

	c := &Conn{
		nc:      nc,
		enc:     json.NewEncoder(nc),
		pending: make(map[int64]chan proto.Response),
		done:    make(chan struct{}),
		onEvent: onEvent,
	}
	go c.readLoop()

	tokBytes, _ := os.ReadFile(filepath.Join(env.StateDir, "client.token"))
	tok := strings.TrimSpace(string(tokBytes))

	var initRes proto.InitializeResult
	err = c.Call(proto.MethodInitialize, proto.InitializeParams{
		Client: proto.ClientInfo{
			Name:     "tack-desktop",
			Version:  clientVersion,
			Attended: tok != "",
		},
		Protocol: proto.Version,
		Token:    tok,
	}, &initRes)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	c.Init = initRes
	if initRes.Protocol < proto.Version {
		c.Warning = fmt.Sprintf("daemon %s speaks protocol %d (app speaks %d)", initRes.Daemon.Version, initRes.Protocol, proto.Version)
	}
	return c, nil
}

func connectSocket(sockPath string, spawn func() error, wait time.Duration) (net.Conn, error) {
	nc, err := net.Dial("unix", sockPath)
	if err == nil {
		return nc, nil
	}
	if !isSocketDown(err) {
		return nil, fmt.Errorf("connect %s: %w", sockPath, err)
	}
	if spawn == nil {
		return nil, fmt.Errorf("no tack daemon is running at %s (%w)", sockPath, err)
	}
	if err := spawn(); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		if nc, err = net.Dial("unix", sockPath); err == nil {
			return nc, nil
		}
		if !isSocketDown(err) {
			return nil, fmt.Errorf("connect %s: %w", sockPath, err)
		}
	}
	return nil, fmt.Errorf("started tack daemon, but %s did not answer within %s: %w", sockPath, wait, err)
}

func isSocketDown(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

func findTackBinary(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	// 1. Bundled inside Tack.app/Contents/MacOS/tackd (DESIGN §11.1) or beside the executable.
	if self, err := os.Executable(); err == nil {
		dir := filepath.Dir(self)
		for _, cand := range []string{"tackd", "tack"} {
			p := filepath.Join(dir, cand)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, nil
			}
		}
	}
	// 2. ~/.local/bin/tack (README Quickstart location).
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".local", "bin", "tack")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	// 3. PATH lookup.
	if p, err := exec.LookPath("tack"); err == nil {
		return p, nil
	}
	return "", errors.New("could not find tack binary (checked app bundle tackd, ~/.local/bin/tack, and PATH)")
}

func spawnDaemonDetached(cfgPath, stateDir, explicitBin string) error {
	exe, err := findTackBinary(explicitBin)
	if err != nil {
		return err
	}
	logPath := filepath.Join(stateDir, "logs", "daemon.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()

	args := []string{"daemon", "run"}
	if cfgPath != "" {
		args = append(args, "-config", cfgPath)
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdout = lf
	cmd.Stderr = lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting %s: %w", exe, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (c *Conn) readLoop() {
	defer func() {
		close(c.done)
		c.mu.Lock()
		for id, ch := range c.pending {
			close(ch)
			delete(c.pending, id)
		}
		c.mu.Unlock()
	}()

	sc := bufio.NewScanner(c.nc)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var probe struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &probe) != nil {
			continue
		}
		if probe.Method == proto.MethodSessionEvent && len(probe.ID) == 0 {
			var ev proto.SessionEventParams
			if json.Unmarshal(probe.Params, &ev) == nil {
				c.evMu.RLock()
				fn := c.onEvent
				c.evMu.RUnlock()
				if fn != nil {
					fn(ev)
				}
			}
			continue
		}
		if len(probe.ID) > 0 {
			var id int64
			if json.Unmarshal(probe.ID, &id) != nil {
				continue
			}
			var resp proto.Response
			if json.Unmarshal(line, &resp) != nil {
				continue
			}
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id)
			c.mu.Unlock()
			if ch != nil {
				ch <- resp
			}
		}
	}
}

func (c *Conn) Call(method string, params any, out any) error {
	id := c.nextID.Add(1)
	rawID, _ := json.Marshal(id)
	rawParams, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan proto.Response, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return errors.New("daemon connection closed")
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()

	c.encMu.Lock()
	err = c.enc.Encode(proto.Request{
		JSONRPC: "2.0",
		ID:      rawID,
		Method:  method,
		Params:  rawParams,
	})
	c.encMu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}

	resp, ok := <-ch
	if !ok {
		return errors.New("daemon connection closed while awaiting reply")
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out != nil && len(resp.Result) > 0 {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}

// LeaveAuto downgrades an idle session that was left in auto mode back to ask before reopening it (ADR-011).
func LeaveAuto(c *Conn, workspace string, id proto.SessionID) error {
	var listed proto.SessionListResult
	if err := c.Call(proto.MethodSessionList, proto.SessionListParams{Workspace: workspace}, &listed); err != nil {
		return err
	}
	for _, s := range listed.Sessions {
		if s.ID != id || s.Mode != proto.ModeAuto {
			continue
		}
		err := c.Call(proto.MethodSessionSetMode, proto.SessionSetModeParams{Session: id, Mode: proto.ModeAsk}, nil)
		if pe, ok := errors.AsType[*proto.Error](err); ok && pe.Code == proto.CodeBusy {
			return nil // turn currently running
		}
		if err != nil {
			return fmt.Errorf("session was left in auto mode and could not be moved to ask: %w", err)
		}
	}
	return nil
}
