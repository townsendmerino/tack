package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/townsendmerino/tack/internal/daemon"
	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/tui"
)

// opener opens sessions in one workspace for the screen.
type opener struct {
	c    *daemon.Conn
	ws   string
	mode proto.Mode // a new session's
}

// create makes a new session. The screen starts in auto only when the owner said so: by -mode or by [session] mode in his
// own config.toml (startMode reads nothing else), so a start in auto is confirmed.
func (o opener) create() (proto.SessionID, error) {
	var r proto.SessionNewResult
	err := o.c.Call(proto.MethodSessionNew, proto.SessionNewParams{Workspace: o.ws, Model: "main", Mode: o.mode, Confirmed: o.mode == proto.ModeAuto}, &r)
	return r.Session, err
}

func (o opener) subscribe(id proto.SessionID) error {
	return o.c.Call(proto.MethodSessionSubscribe, proto.SessionSubscribeParams{Session: id}, nil)
}

// open is the picker's Open: the session id, or a new one for "", subscribed to.
func (o opener) open(id proto.SessionID) (tui.Backend, error) {
	var err error
	if id == "" {
		id, err = o.create()
	} else {
		err = o.leaveAuto(id)
	}
	if err == nil {
		err = o.subscribe(id)
	}
	if err != nil {
		return nil, err
	}
	return tuiBackend{c: o.c, sess: id}, nil
}

// leaveAuto moves an earlier session that was left in auto to ask, so that choosing a row never puts the screen in auto:
// auto is confirmed each time it is entered. Its mode is read now, not from the rows, which may be old. A session whose
// turn is running keeps its mode, which cannot change during a turn.
func (o opener) leaveAuto(id proto.SessionID) error {
	all, err := o.sessions()
	if err != nil {
		return err
	}
	for _, s := range all {
		if s.ID != id || s.Mode != proto.ModeAuto {
			continue
		}
		err := o.c.Call(proto.MethodSessionSetMode, proto.SessionSetModeParams{Session: id, Mode: proto.ModeAsk}, nil)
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
func (o opener) sessions() ([]proto.SessionInfo, error) {
	var r proto.SessionListResult
	err := o.c.Call(proto.MethodSessionList, proto.SessionListParams{Workspace: o.ws}, &r)
	return r.Sessions, err
}

// picker is the start picker for the workspace, or nil when it has no earlier session to offer. A list that fails offers
// none: tack then starts a new session, as it does without a picker.
func (o opener) picker() *tui.Picker {
	all, err := o.sessions()
	if err != nil {
		return nil
	}
	rows := tui.PickerSessions(all)
	if len(rows) == 0 {
		return nil
	}
	return &tui.Picker{Workspace: homePath(o.ws), Sessions: rows, Open: o.open}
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
