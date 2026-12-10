package core

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/townsendmerino/tack/internal/proto"
	"github.com/townsendmerino/tack/internal/store"
)

// followups is a session's queue of follow-ups (session/prompt with queue; DESIGN §6.3): next tasks sent while a turn
// ran. After a turn ends normally the first that is not waiting starts as a turn of its own; a waiting one starts only
// by session/followup. Under session.mu.
type followups struct {
	items []queuedFollowup
	made  int // ids issued so far, from the log on a reopened session: the next is "f<made+1>"
}

type queuedFollowup struct {
	id      string
	content []proto.ContentBlock
	waiting bool // only session/followup starts it: it was queued before or during an abnormal end, or was left steering
}

// wait marks every queued follow-up waiting: a turn ended in a way that asks the user something first.
func (q *followups) wait() {
	for i := range q.items {
		q.items[i].waiting = true
	}
}

// next is the id of the first follow-up that is not waiting, or "" for none.
func (q *followups) next() string {
	for _, f := range q.items {
		if !f.waiting {
			return f.id
		}
	}
	return ""
}

// followupsFrom is the queue a session's log describes: every followup.queued not yet resolved, in order, each waiting
// as the live session had it (session.endTurn): a turn.end that is not normal makes every follow-up queued before it
// waiting, and so does a last turn the log holds no turn.end for (the daemon stopped mid-turn).
func followupsFrom(history []proto.Event) followups {
	var q followups
	issued := map[string]bool{} // a refused send queues an id again; it counts once
	open := false               // a user.message with no turn.end after it yet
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
			f := queuedFollowup{id: p.ID, content: p.Content, waiting: p.Waiting}
			if p.At != nil {
				q.items = slices.Insert(q.items, min(max(*p.At, 0), len(q.items)), f)
			} else {
				q.items = append(q.items, f)
			}
		case proto.FollowupResolved:
			q.remove(p.ID)
		case proto.TurnEnd:
			open = false
			if !normalStop(p.StopReason) {
				q.wait()
			}
		case proto.UserMessage:
			open = true
		}
	}
	if open {
		q.wait()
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
func (s *session) queueFollowup(content []proto.ContentBlock, only, waiting bool) (string, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.mu.Lock()
	if only && !s.running && s.ending == 0 {
		s.mu.Unlock()
		return "", nil
	}
	// Queued while a turn that ended abnormally is ending: it waits, as what was queued before that end does, and the
	// event says so, since the log shows it after the turn.end.
	waiting = waiting || (!s.running && s.ending != 0 && s.endedAbnormally)
	s.queue.made++
	f := queuedFollowup{id: fmt.Sprintf("f%d", s.queue.made), content: content, waiting: waiting}
	s.queue.items = append(s.queue.items, f)
	s.mu.Unlock()
	if err := s.appendAside(proto.EvFollowupQueued, proto.FollowupQueued{ID: f.id, Content: content, Waiting: waiting}); err != nil {
		s.mu.Lock()
		s.queue.remove(f.id) // never queued, as the log says; no sender can have taken it, since senders take wmu first
		s.mu.Unlock()
		return "", err
	}
	return f.id, nil
}

// afterTurn runs as turn's goroutine ends, with its stop reason and left, the steering it ended before delivering.
// That steering is queued waiting: the user wrote it for the turn that ended, so it goes back to them, never on as a
// turn of its own. After a normal end (end_turn, done) the first follow-up that is not waiting starts as a turn of its
// own; after any other end the follow-ups queued before it wait for session/followup, then and after later turns, since
// that ending asks the user something first (Francis, 2026-11-30, the harness-ideas task's HA-4). The turn marks them
// as it ends (session.endTurn), not here: a turn started in between may have queued more, which are not its to mark.
// It clears
// session.ending for turn last, under the same lock it reads the queue under, so a prompt queued while the turn was
// ending is never left behind after a normal end.
func (c *Core) afterTurn(s *session, stop string, turn uint64, left []string) {
	for _, t := range left {
		if _, err := s.queueFollowup([]proto.ContentBlock{proto.Text(t)}, false, true); err != nil {
			// Not queued: say so with its text, so the user can send it again.
			s.followupError("steering the turn ended before delivering could not be queued (" + err.Error() + "): " + t)
		}
	}
	start := normalStop(stop)
	for {
		s.mu.Lock()
		id := s.queue.next()
		if !start || id == "" || s.running {
			if s.ending == turn {
				s.ending = 0
			}
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		if _, perr := c.sendFollowup(s, id, true); perr == nil || perr.Code != proto.CodeNoFollowup {
			start = false // started, or refused (busy, halted, draining): it stays queued; clear ending and stop
		}
	}
}

// followupError tells the subscribers of a follow-up failure the log does not record.
func (s *session) followupError(msg string) {
	if ev, err := proto.NewEvent(0, time.Now(), proto.EvError, 0, proto.ErrorEvent{Class: "followup", Message: msg}); err == nil {
		s.emit(ev)
	}
}

// resolveFollowup records followup.resolved for the queued follow-up id and takes it off the queue, returning it and the
// place it had. One whose event cannot be recorded stays queued, as the log says. The caller holds wmu, which every
// other removal holds too.
func (s *session) resolveFollowup(id, action string) (queuedFollowup, int, *proto.Error) {
	at := func() int { return slices.IndexFunc(s.queue.items, func(f queuedFollowup) bool { return f.id == id }) }
	s.mu.Lock()
	found := at() >= 0
	s.mu.Unlock()
	if !found {
		return queuedFollowup{}, 0, &proto.Error{Code: proto.CodeNoFollowup, Message: fmt.Sprintf("no follow-up %q is queued in %s", id, s.id)}
	}
	err := s.appendAside(proto.EvFollowupResolved, proto.FollowupResolved{ID: id, Action: action})
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(err, store.ErrLogBusy) {
		return queuedFollowup{}, 0, &proto.Error{Code: proto.CodeBusy, Message: fmt.Sprintf("session %s's log is open in another tack process; follow-up %s stays queued", s.id, id)}
	}
	if err != nil {
		return queuedFollowup{}, 0, &proto.Error{Code: proto.CodeInternalError, Message: fmt.Sprintf("follow-up %s stays queued: recording its %s: %v", id, action, err)}
	}
	i := at()
	f, _ := s.queue.remove(id)
	return f, i, nil
}

// sendFollowup starts the queued follow-up id as a turn. It records followup.resolved send and takes the follow-up off
// the queue under wmu, so two senders (afterTurn and a user's session/followup) never both start it, and before the
// turn's user.message: a daemon that stops between the two leaves the follow-up resolved, so a reopened session never
// runs it twice. One whose resolution cannot be recorded is not started. A start that is refused puts it back where it
// was and records followup.queued again, with the same id and its place (At), so the log still shows it waiting, in the
// same order; if that cannot be recorded, an error event carries its text. Either refusal leaves it waiting, for the
// user to send, when nothing would retry it: waitIfRefused (afterTurn's own start), or no turn running or ending, whose
// afterTurn would see it (that turn's afterTurn may have run while it was out of the queue).
func (c *Core) sendFollowup(s *session, id string, waitIfRefused bool) (int64, *proto.Error) {
	// wmu first: queueFollowup holds it from putting a follow-up in the queue until its followup.queued is recorded or,
	// failing that, the follow-up is taken out again. So a follow-up is taken only once the log says it was queued.
	s.wmu.Lock()
	f, i, perr := s.resolveFollowup(id, proto.FollowupSend)
	if perr != nil {
		s.mu.Lock()
		if j := slices.IndexFunc(s.queue.items, func(f queuedFollowup) bool { return f.id == id }); j >= 0 {
			s.queue.items[j].waiting = s.queue.items[j].waiting || waitIfRefused || (!s.running && s.ending == 0)
		}
		s.mu.Unlock()
		if waitIfRefused && perr.Code != proto.CodeNoFollowup { // afterTurn's own start: no caller will see the refusal
			s.followupError(perr.Message)
		}
		s.wmu.Unlock()
		return 0, perr
	}
	s.wmu.Unlock() // before the prompt, whose turn records under wmu
	res, perr := c.prompt(proto.SessionPromptParams{Session: s.id, Content: f.content})
	if perr != nil {
		s.mu.Lock()
		f.waiting = f.waiting || waitIfRefused || (!s.running && s.ending == 0)
		at := min(i, len(s.queue.items))
		s.queue.items = slices.Insert(s.queue.items, at, f)
		s.mu.Unlock()
		if err := s.recordAside(proto.EvFollowupQueued, proto.FollowupQueued{ID: f.id, Content: f.content, At: &at, Waiting: f.waiting}); err != nil {
			var text strings.Builder
			for _, b := range f.content {
				text.WriteString(b.Text)
			}
			s.followupError(fmt.Sprintf("follow-up %s is queued, but the log could not record that again (%v), so it is lost if the daemon stops: %s", f.id, err, text.String()))
		}
		return 0, perr
	}
	return res.(proto.SessionPromptResult).Seq, nil
}

// normalStop reports whether a turn that stopped so ended normally, letting the next follow-up start on its own.
func normalStop(stop string) bool { return stop == proto.StopEndTurn || stop == proto.StopDone }

// followup is session/followup: send a queued follow-up now, or drop it.
func (c *Core) followup(p proto.SessionFollowupParams) (any, *proto.Error) {
	s, perr := c.session(p.Session)
	if perr != nil {
		return nil, perr
	}
	switch p.Action {
	case proto.FollowupSend:
		seq, perr := c.sendFollowup(s, p.ID, false)
		if perr != nil {
			return nil, perr
		}
		return proto.SessionFollowupResult{Seq: seq}, nil
	case proto.FollowupDrop:
		s.wmu.Lock() // as sendFollowup: a follow-up whose queuing is still being recorded is not there yet
		_, _, perr := s.resolveFollowup(p.ID, proto.FollowupDrop)
		s.wmu.Unlock()
		if perr != nil {
			return nil, perr
		}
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
	s.steers.Add(text)
	return proto.SessionSteerResult{}, nil
}
