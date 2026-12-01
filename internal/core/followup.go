package core

import (
	"fmt"
	"slices"
	"strings"

	"github.com/townsendmerino/tack/internal/proto"
)

// followups is a session's queue of follow-ups (session/prompt with queue; DESIGN §6.3): next tasks sent while a turn
// ran, each started as a turn of its own once a turn ends normally. Under session.mu.
type followups struct {
	items []queuedFollowup
	made  int // ids issued so far, from the log on a reopened session: the next is "f<made+1>"
}

type queuedFollowup struct {
	id      string
	content []proto.ContentBlock
}

// followupsFrom is the queue a session's log describes: every followup.queued not yet resolved, in order.
func followupsFrom(history []proto.Event) followups {
	var q followups
	issued := map[string]bool{} // a refused send queues an id again; it counts once
	for _, ev := range history {
		v, err := ev.Decode()
		if err != nil {
			continue
		}
		switch p := v.(type) {
		case proto.FollowupQueued:
			if !issued[p.ID] {
				issued[p.ID] = true
				q.made++
			}
			q.items = append(q.items, queuedFollowup{id: p.ID, content: p.Content})
		case proto.FollowupResolved:
			q.remove(p.ID)
		}
	}
	return q
}

func (q *followups) remove(id string) (queuedFollowup, bool) {
	i := slices.IndexFunc(q.items, func(f queuedFollowup) bool { return f.id == id })
	if i < 0 {
		return queuedFollowup{}, false
	}
	f := q.items[i]
	q.items = slices.Delete(q.items, i, i+1)
	return f, true
}

// queueFollowup queues content as a follow-up and records followup.queued, when only is false or a turn is running or
// ending (session.ending: ended, its afterTurn not yet done). It holds wmu across the check and the append, so the event
// cannot fall after the running turn's turn.end, which the turn records under wmu too. While a turn ends, the follow-up
// joins the queue behind those already in it, and that turn's afterTurn starts the first. It returns the follow-up's id,
// or "" when only was set and no turn ran or was ending, which the caller then starts at once.
func (s *session) queueFollowup(content []proto.ContentBlock, only bool) string {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	if only && !s.running && s.ending == 0 {
		s.mu.Unlock()
		return ""
	}
	s.queue.made++
	f := queuedFollowup{id: fmt.Sprintf("f%d", s.queue.made), content: content}
	s.queue.items = append(s.queue.items, f)
	s.mu.Unlock()
	s.appendAside(proto.EvFollowupQueued, proto.FollowupQueued{ID: f.id, Content: content})
	return f.id
}

// afterTurn runs as turn's goroutine ends, with its stop reason. Steering the turn ended before delivering is queued as a
// follow-up. After a normal end (end_turn, done) the first follow-up starts as a turn of its own; after any other end
// every follow-up waits for session/followup, since that ending asks the user something first (Francis, 2026-11-30, the
// harness-ideas task's HA-4). It clears session.ending for turn last, under the same lock it reads the queue under, so a
// prompt queued while the turn was ending is never left waiting after a normal end.
func (c *Core) afterTurn(s *session, stop string, turn uint64) {
	s.mu.Lock()
	left := s.leftSteers
	s.leftSteers = nil
	s.mu.Unlock()
	for _, t := range left {
		s.queueFollowup([]proto.ContentBlock{proto.Text(t)}, false)
	}
	normal := stop == proto.StopEndTurn || stop == proto.StopDone
	for {
		s.mu.Lock()
		if !normal || len(s.queue.items) == 0 || s.running {
			if s.ending == turn {
				s.ending = 0
			}
			s.mu.Unlock()
			return
		}
		id := s.queue.items[0].id
		s.mu.Unlock()
		if _, perr := c.sendFollowup(s, id); perr == nil || perr.Code != proto.CodeNoFollowup {
			normal = false // started, or refused (busy, halted, draining): it stays queued; clear ending and stop
		}
	}
}

// endSteers takes the steering the ending turn did not deliver into leftSteers. The caller holds s.mu and is clearing
// running: a steer is added only while running (Core.steer, under s.mu), so none sent into this turn can reach the next.
func (s *session) endSteers() {
	s.leftSteers = append(s.leftSteers, s.loop.TakeSteers()...)
}

// sendFollowup starts the queued follow-up id as a turn. It takes the follow-up off the queue under s.mu, so two senders
// (afterTurn and a user's session/followup) never both start it, and records followup.resolved send before the turn's
// user.message: a daemon that stops between the two leaves the follow-up resolved, so a reopened session never runs it
// twice. A start that is refused puts it back where it was and records followup.queued again, with the same id, so the
// log still shows it waiting.
func (c *Core) sendFollowup(s *session, id string) (int64, *proto.Error) {
	s.mu.Lock()
	i := slices.IndexFunc(s.queue.items, func(f queuedFollowup) bool { return f.id == id })
	if i < 0 {
		s.mu.Unlock()
		return 0, &proto.Error{Code: proto.CodeNoFollowup, Message: fmt.Sprintf("no follow-up %q is queued in %s", id, s.id)}
	}
	f := s.queue.items[i]
	s.queue.items = slices.Delete(s.queue.items, i, i+1)
	s.mu.Unlock()
	s.recordAside(proto.EvFollowupResolved, proto.FollowupResolved{ID: id, Action: proto.FollowupSend})
	res, perr := c.prompt(proto.SessionPromptParams{Session: s.id, Content: f.content})
	if perr != nil {
		s.mu.Lock()
		s.queue.items = slices.Insert(s.queue.items, min(i, len(s.queue.items)), f)
		s.mu.Unlock()
		s.recordAside(proto.EvFollowupQueued, proto.FollowupQueued{ID: f.id, Content: f.content})
		return 0, perr
	}
	return res.(proto.SessionPromptResult).Seq, nil
}

// followup is session/followup: send a queued follow-up now, or drop it.
func (c *Core) followup(p proto.SessionFollowupParams) (any, *proto.Error) {
	s, perr := c.session(p.Session)
	if perr != nil {
		return nil, perr
	}
	switch p.Action {
	case proto.FollowupSend:
		seq, perr := c.sendFollowup(s, p.ID)
		if perr != nil {
			return nil, perr
		}
		return proto.SessionFollowupResult{Seq: seq}, nil
	case proto.FollowupDrop:
		s.mu.Lock()
		_, ok := s.queue.remove(p.ID)
		s.mu.Unlock()
		if !ok {
			return nil, &proto.Error{Code: proto.CodeNoFollowup, Message: fmt.Sprintf("no follow-up %q is queued in %s", p.ID, s.id)}
		}
		s.recordAside(proto.EvFollowupResolved, proto.FollowupResolved{ID: p.ID, Action: proto.FollowupDrop})
		return proto.SessionFollowupResult{}, nil
	}
	return nil, &proto.Error{Code: proto.CodeInvalidParams, Message: fmt.Sprintf("action %q: want %q or %q", p.Action, proto.FollowupSend, proto.FollowupDrop)}
}

// steer is session/steer: the running turn gets the text at its next request boundary (loop.Session.Steer).
func (c *Core) steer(p proto.SessionSteerParams) (any, *proto.Error) {
	s, perr := c.session(p.Session)
	if perr != nil {
		return nil, perr
	}
	var text string
	for _, b := range p.Content {
		if b.Type != "text" {
			return nil, &proto.Error{Code: proto.CodeInvalidParams, Message: "content type " + b.Type + " is not supported yet"}
		}
		text += b.Text
	}
	if strings.TrimSpace(text) == "" {
		return nil, &proto.Error{Code: proto.CodeInvalidParams, Message: "a steer needs text"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return nil, &proto.Error{Code: proto.CodeNotRunning, Message: "no turn is running in " + string(s.id) + "; send a prompt instead"}
	}
	s.loop.Steer(text)
	return proto.SessionSteerResult{}, nil
}
