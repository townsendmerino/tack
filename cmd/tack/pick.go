package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/tui"
)

// eventGate buffers replay events from a newly subscribed connection until the screen has reset for that session,
// then forwards live events directly in arrival order.
type eventGate struct {
	mu    sync.Mutex
	ready bool
	buf   []proto.SessionEventParams
	send  func(proto.SessionEventParams)
}

func (g *eventGate) push(e proto.SessionEventParams) {
	g.mu.Lock()
	if !g.ready {
		g.buf = append(g.buf, e)
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()
	g.send(e)
}

func (g *eventGate) release() {
	go func() {
		for {
			g.mu.Lock()
			if len(g.buf) == 0 {
				g.ready = true
				g.mu.Unlock()
				return
			}
			batch := g.buf
			g.buf = nil
			g.mu.Unlock()
			for _, e := range batch {
				g.send(e)
			}
		}
	}()
}

// opener opens sessions in one workspace for the screen and tracks its active connection and session.
type opener struct {
	mu       sync.Mutex
	c        *daemon.Conn
	replaced chan struct{}
	dial     func() (*daemon.Conn, error)
	onEvent  func(proto.Event)
	onLost   func()
	ws       string
	mode     proto.Mode // a new session's
	active   proto.SessionID
}

// newOpener binds c as the screen's initial connection, filtering incoming events to the active session and calling
// onLost only when the current connection drops unexpectedly (not when replaced on a session switch or closed at exit).
func newOpener(c *daemon.Conn, ws string, mode proto.Mode, dial func() (*daemon.Conn, error), onEvent func(proto.Event), onLost func()) *opener {
	o := &opener{
		c:        c,
		replaced: make(chan struct{}),
		dial:     dial,
		onEvent:  onEvent,
		onLost:   onLost,
		ws:       ws,
		mode:     mode,
	}
	if onEvent != nil {
		c.OnEvent = o.deliver
	}
	o.watchConn(c, o.replaced)
	return o
}

func (o *opener) watchConn(c *daemon.Conn, replaced <-chan struct{}) {
	if c == nil || o.onLost == nil {
		return
	}
	onLost := o.onLost
	go func() {
		select {
		case <-c.Done():
			select {
			case <-replaced:
			default:
				onLost()
			}
		case <-replaced:
		}
	}()
}

// close shuts down the active connection cleanly without firing onLost.
func (o *opener) close() error {
	o.mu.Lock()
	c := o.c
	o.c = nil
	o.active = ""
	if o.replaced != nil {
		close(o.replaced)
		o.replaced = nil
	}
	o.mu.Unlock()
	if c != nil {
		return c.Close()
	}
	return nil
}

func (o *opener) conn() *daemon.Conn {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.c
}

func (o *opener) current() proto.SessionID {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.active
}

func (o *opener) setActive(id proto.SessionID) {
	o.mu.Lock()
	o.active = id
	o.mu.Unlock()
}

func (o *opener) replaceConn(next *daemon.Conn, id proto.SessionID) {
	o.mu.Lock()
	old := o.c
	if o.replaced != nil {
		close(o.replaced)
	}
	replaced := make(chan struct{})
	o.c = next
	o.active = id
	o.replaced = replaced
	o.mu.Unlock()
	o.watchConn(next, replaced)
	if old != nil && old != next {
		_ = old.Close()
	}
}

func (o *opener) deliver(e proto.SessionEventParams) {
	o.mu.Lock()
	active := o.active
	fn := o.onEvent
	o.mu.Unlock()
	if fn != nil && active != "" && e.Session == active {
		fn(e.Event)
	}
}

// create makes a new session on the active connection. The screen starts in auto only when the owner said so: by -mode
// or by [session] mode in his own config.toml (startMode reads nothing else), so a start in auto is confirmed.
func (o *opener) create() (proto.SessionID, error) {
	return o.createOn(o.conn())
}

func (o *opener) createOn(c *daemon.Conn) (proto.SessionID, error) {
	var r proto.SessionNewResult
	err := c.Call(proto.MethodSessionNew, proto.SessionNewParams{Workspace: o.ws, Model: "main", Mode: o.mode, Confirmed: o.mode == proto.ModeAuto}, &r)
	return r.Session, err
}

// subscribe marks id as the active session and subscribes to it on the active connection.
func (o *opener) subscribe(id proto.SessionID) error {
	o.setActive(id)
	err := subscribeOn(o.conn(), id)
	if err != nil {
		o.setActive("")
	}
	return err
}

func subscribeOn(c *daemon.Conn, id proto.SessionID) error {
	return c.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: id}, nil)
}

// open is the picker's Open: the session id, or a new one for "", subscribed to. Switching away from an already-open
// session dials a fresh connection when dial is configured and closes the previous one so the daemon unsubscribes it.
func (o *opener) open(id proto.SessionID) (tui.Backend, error) {
	o.mu.Lock()
	prev := o.active
	curConn := o.c
	dial := o.dial
	hasHandler := o.onEvent != nil
	o.mu.Unlock()

	if id != "" && id == prev {
		return tuiBackend{c: curConn, sess: id}, nil
	}

	conn := curConn
	redialed := false
	if prev != "" && dial != nil {
		var err error
		conn, err = dial()
		if err != nil {
			return nil, err
		}
		redialed = true
	}

	var gate *eventGate
	if hasHandler {
		gate = &eventGate{send: o.deliver}
		conn.OnEvent = gate.push
	}

	var err error
	if id == "" {
		id, err = o.createOn(conn)
	} else {
		err = o.leaveAutoOn(conn, id)
	}
	if err == nil {
		if !redialed {
			o.setActive(id)
		}
		err = subscribeOn(conn, id)
		if err != nil && !redialed {
			o.setActive(prev)
		}
	}
	if err != nil {
		if redialed {
			_ = conn.Close()
		} else if hasHandler && curConn != nil {
			curConn.OnEvent = o.deliver
		}
		return nil, err
	}

	if redialed {
		o.replaceConn(conn, id)
	} else {
		o.setActive(id)
	}
	var ready func()
	if gate != nil {
		ready = gate.release
	}
	return tuiBackend{c: conn, sess: id, ready: ready}, nil
}

// leaveAuto moves an earlier session that was left in auto to ask, so that choosing a row never puts the screen in auto:
// auto is confirmed each time it is entered. Its mode is read now, not from the rows, which may be old. A session whose
// turn is running keeps its mode, which cannot change during a turn.
func (o *opener) leaveAuto(id proto.SessionID) error {
	return o.leaveAutoOn(o.conn(), id)
}

func (o *opener) leaveAutoOn(c *daemon.Conn, id proto.SessionID) error {
	all, err := sessionsOn(c, o.ws)
	if err != nil {
		return err
	}
	for _, s := range all {
		if s.ID != id || s.Mode != proto.ModeAuto {
			continue
		}
		err := c.Call(proto.MethodSessionSetMode, proto.SessionSetModeParams{Session: id, Mode: proto.ModeAsk}, nil)
		if pe, ok := errors.AsType[*proto.Error](err); ok && pe.Code == proto.CodeBusy {
			return nil // a turn is running; or another tack process has the log, which the subscribe refuses
		}
		if err != nil {
			return fmt.Errorf("it was left in auto mode and could not be moved to ask: %w", err)
		}
	}
	return nil
}

// sessions is every session in the workspace.
func (o *opener) sessions() ([]proto.SessionInfo, error) {
	return sessionsOn(o.conn(), o.ws)
}

func sessionsOn(c *daemon.Conn, ws string) ([]proto.SessionInfo, error) {
	var r proto.SessionListResult
	err := c.Call(proto.MethodSessionList, proto.SessionListParams{Workspace: ws}, &r)
	return r.Sessions, err
}

// picker is the session picker for the workspace, or nil when it has no earlier session to offer. A list that fails
// offers none: tack then starts a new session, as it does without a picker.
func (o *opener) picker() *tui.Picker {
	all, err := o.sessions()
	if err != nil {
		return nil
	}
	rows := tui.PickerSessions(all)
	if len(rows) == 0 {
		return nil
	}
	return &tui.Picker{Workspace: homePath(o.ws), Sessions: rows, Current: o.current(), Open: o.open}
}

// homePath is p with the user's home directory written ~.
func homePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if rest, ok := strings.CutPrefix(p, home); ok && (rest == "" || rest[0] == filepath.Separator) {
		return "~" + rest
	}
	return p
}
