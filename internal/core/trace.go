package core

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
	"github.com/townsendmerino/tack/internal/trace"
)

// traceGet implements trace/get: derives Session's span tree (including child subagent sessions) from the store.
func (c *Core) traceGet(p proto.TraceGetParams) (proto.TraceGetResult, *proto.Error) {
	if c.opt.Store == nil {
		return proto.TraceGetResult{}, &proto.Error{Code: proto.CodeInvalidRequest, Message: "trace/get: this session core has no store"}
	}
	if !store.ValidSessionID(p.Session) {
		return proto.TraceGetResult{}, &proto.Error{Code: proto.CodeInvalidParams, Message: "trace/get: invalid session id"}
	}
	evs, err := c.opt.Store.Events(p.Session, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return proto.TraceGetResult{}, &proto.Error{Code: proto.CodeUnknownSession, Message: "trace/get: session not found: " + string(p.Session)}
		}
		return proto.TraceGetResult{}, &proto.Error{Code: proto.CodeInternalError, Message: "trace/get: " + err.Error()}
	}
	children := loadChildSessionEvents(c.opt.Store, p.Session)
	tr := trace.Build(p.Session, evs, children)
	raw, err := json.Marshal(tr)
	if err != nil {
		return proto.TraceGetResult{}, &proto.Error{Code: proto.CodeInternalError, Message: "trace/get: marshal: " + err.Error()}
	}
	return proto.TraceGetResult{Trace: raw}, nil
}

func loadChildSessionEvents(st *store.Store, parent proto.SessionID) map[proto.SessionID][]proto.Event {
	ids, err := st.Sessions()
	if err != nil {
		return nil
	}
	var out map[proto.SessionID][]proto.Event
	for _, cid := range ids {
		if cid == parent {
			continue
		}
		cevs, err := st.Events(cid, 0)
		if err != nil || len(cevs) == 0 || cevs[0].Type != proto.EvSessionCreated {
			continue
		}
		v, err := cevs[0].Decode()
		if err != nil {
			continue
		}
		if v.(proto.SessionCreated).Parent == parent {
			if out == nil {
				out = map[proto.SessionID][]proto.Event{}
			}
			out[cid] = cevs
		}
	}
	return out
}
