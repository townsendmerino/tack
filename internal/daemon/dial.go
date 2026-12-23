package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/townsendmerino/tack/internal/core"
	"github.com/townsendmerino/tack/internal/proto"
)

// ErrNotRunning is Dial finding no daemon, with nothing to start one.
var ErrNotRunning = errors.New("no tack daemon is running")

// Conn is a client's initialized connection to the daemon.
type Conn struct {
	*core.Client
	Init proto.InitializeResult
	// Warning is set when the daemon speaks an older protocol than this client, which then works at the daemon's.
	Warning string
	// PID is the daemon's, from its holder record read just before the initialize it answered: a daemon that takes
	// initialize is serving and not draining, so the record then was its own. 0 when none was readable.
	PID int
	nc  net.Conn
}

// Close closes the connection.
func (c *Conn) Close() error { return c.nc.Close() }

// Dial connects to the daemon in stateDir and initializes the connection, presenting the client token when this
// client can read it (privileged) and none when it cannot. When no daemon answers and spawn is not nil, Dial calls
// spawn once (the first tack that finds no daemon starts one, DESIGN §6.1) and waits up to wait for the socket. With
// spawn nil it returns ErrNotRunning. A socket this client cannot reach for another reason is that error, not
// ErrNotRunning.
//
// A daemon that shuts down between the dial and the initialize refuses it: with the connection closed (core.ErrClosed)
// once its drain is over, since it closes its connections before it lets go of the lock, or with CodeShuttingDown
// while it drains, as it takes no new turn. Its socket may still be bound then, and would refuse again, so Dial first
// waits for that socket to go or the lock to be free (awaitGone). It then starts over, once, as it began: with spawn,
// and waiting up to wait for a socket, which the next daemon binds once the draining one has let go.
func Dial(stateDir string, client proto.ClientInfo, spawn func() error, wait time.Duration) (*Conn, error) {
	path := SocketPath(stateDir)
	if err := CheckSocketPath(path); err != nil {
		return nil, err
	}
	nc, sock, err := connect(path, spawn, wait)
	for attempt := 1; ; attempt++ {
		if err != nil {
			return nil, err
		}
		if dialHook != nil {
			dialHook()
		}
		cl := core.NewClient(nc)
		var init proto.InitializeResult
		tok, _ := ReadToken(stateDir) // a client that cannot read it connects unprivileged
		pid := 0
		if h := ReadHolder(stateDir); !h.Stopping {
			pid = h.PID
		}
		err = cl.Call(proto.MethodInitialize, proto.InitializeParams{Client: client, Protocol: proto.Version, Token: tok}, &init)
		var pe *proto.Error
		going := errors.Is(err, core.ErrClosed) || errors.As(err, &pe) && pe.Code == proto.CodeShuttingDown
		if going && attempt == 1 { // the daemon went, or is going, as this client reached it
			nc.Close()
			awaitGone(stateDir, sock, wait)
			nc, sock, err = connect(path, spawn, wait)
			continue
		}
		if err != nil {
			nc.Close()
			return nil, err
		}
		return &Conn{Client: cl, Init: init, Warning: versionWarning(proto.Version, init), PID: pid, nc: nc}, nil
	}
}

// connect dials the socket at path. When no daemon answers and spawn is not nil, it calls spawn once and waits up to
// wait for the socket; with spawn nil it waits up to wait for one that is starting, and then returns ErrNotRunning.
// With the connection it returns the socket file it dialed, as stat saw it just before the dial (nil if it could not).
func connect(path string, spawn func() error, wait time.Duration) (net.Conn, fs.FileInfo, error) {
	sock, _ := os.Stat(path)
	nc, err := net.Dial("unix", path)
	if err == nil {
		return nc, sock, nil
	}
	if !notRunning(err) {
		return nil, nil, fmt.Errorf("daemon: connecting to %s: %w", path, err)
	}
	if spawn != nil {
		if err := spawn(); err != nil {
			return nil, nil, fmt.Errorf("daemon: starting it: %w", err)
		}
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		sock, _ = os.Stat(path)
		if nc, err = net.Dial("unix", path); err == nil {
			return nc, sock, nil
		}
		if !notRunning(err) {
			return nil, nil, fmt.Errorf("daemon: connecting to %s: %w", path, err)
		}
	}
	if spawn != nil {
		return nil, nil, fmt.Errorf("daemon: started it, but %s did not answer within %s: %w", path, wait, err)
	}
	return nil, nil, fmt.Errorf("%w (%s: %v)", ErrNotRunning, path, err)
}

// awaitGone waits for the daemon in stateDir that refused this client to go: until the socket file sock is no longer at
// its path (unlinked, or replaced by the next daemon's) or no daemon holds the lock. It waits up to wait, or to the
// stopping record's Until when that is later; past that it returns anyway, and the dial that follows decides. With
// sock nil it waits for the lock alone.
func awaitGone(stateDir string, sock fs.FileInfo, wait time.Duration) {
	path := SocketPath(stateDir)
	deadline := time.Now().Add(wait)
	for {
		if sock != nil {
			if now, err := os.Stat(path); err != nil || !os.SameFile(sock, now) {
				return
			}
		}
		if LockFree(stateDir) {
			return
		}
		if h := ReadHolder(stateDir); h.Stopping && h.Until.After(deadline) {
			deadline = h.Until
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// dialHook, when set (tests), runs in Dial between the connection and its initialize.
var dialHook func()

// notRunning says whether a dial's error means no daemon is serving: no socket, or one nobody listens on (a daemon
// that crashed left it).
func notRunning(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

// versionWarning says what a client speaking own should tell its user about the daemon init describes: nothing when
// they agree; that it works at the daemon's older version otherwise (DESIGN §6.1).
func versionWarning(own int, init proto.InitializeResult) string {
	if init.Protocol >= own {
		return ""
	}
	return fmt.Sprintf("tack daemon %s speaks protocol %d and this tack speaks %d; working at %d. Run tack daemon stop to restart it at this version",
		init.Daemon.Version, init.Protocol, own, init.Protocol)
}

// SpawnDetached starts exe with args as a daemon: in a session of its own (setsid), so it outlives the client, its
// terminal and its process group; with stdin from /dev/null, and stdout and stderr appended to logPath (0600, its
// directory 0700). It returns the pid without waiting for the daemon to serve, and reaps it if it exits while this
// process runs.
func SpawnDetached(exe string, args []string, logPath string) (int, error) {
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return 0, err
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer lf.Close()
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("daemon: starting %s: %w", exe, err)
	}
	go cmd.Wait()
	return cmd.Process.Pid, nil
}
