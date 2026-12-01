package loop

import (
	"slices"
	"sync"

	"github.com/townsendmerino/tack/internal/proto"
)

// SteerQueue holds the steering sent to one turn until it reaches a request boundary (DESIGN §6.3, "Steering"). Each
// turn is given its own by its caller (Session.UseSteers, before Start), so steering sent to a turn can never reach
// another: what the turn leaves undelivered stays in its queue for that caller to take after Run returns. Safe for concurrent use: a
// client's call adds while the turn's goroutine takes.
type SteerQueue struct {
	mu    sync.Mutex
	texts []string
}

// Add queues text for the turn. It enters at the turn's next request boundary, as that request goes out: after the
// tool results that answer the response before it, in the same user message, recorded as user.steer.
func (q *SteerQueue) Add(text string) {
	q.mu.Lock()
	q.texts = append(q.texts, text)
	q.mu.Unlock()
}

// Take removes and returns the steering not yet delivered, in the order it was sent.
func (q *SteerQueue) Take() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	t := q.texts
	q.texts = nil
	return t
}

// putBack queues texts again in front of anything added since they were taken.
func (q *SteerQueue) putBack(texts []string) {
	q.mu.Lock()
	q.texts = append(slices.Clone(texts), q.texts...)
	q.mu.Unlock()
}

// UseSteers makes q the steering queue of the turn about to start: the caller makes a new one for each turn, and adds to
// and takes from it itself. Call it before Start, not while a turn runs.
func (s *Session) UseSteers(q *SteerQueue) { s.steers = q }

// Steers is the current turn's steering queue.
func (s *Session) Steers() *SteerQueue { return s.steers }

// Steer adds text to the current turn's queue (Steers().Add), for a caller holding only the session.
func (s *Session) Steer(text string) { s.steers.Add(text) }

// TakeSteers takes the current turn's undelivered steering (Steers().Take).
func (s *Session) TakeSteers() []string { return s.steers.Take() }

// joinSteers adds each queued steer to the tool answer that ends the conversation and returns their texts, not yet
// recorded (recordSteers records them once the request is certain to go out; takeBackSteers undoes them). With no answer
// to join (the turn's first request, or a compaction that took the answer away) the steering stays queued, in order,
// for the next boundary or the caller.
func (s *Session) joinSteers() ([]string, error) {
	texts := s.steers.Take()
	if len(texts) == 0 {
		return nil, nil
	}
	if !s.conv.EndsWithAnswer() {
		s.steers.putBack(texts)
		return nil, nil
	}
	for _, t := range texts {
		if err := s.conv.AddToAnswer(t); err != nil {
			return nil, err
		}
	}
	return texts, nil
}

// takeBackSteers removes steering joinSteers added, for a request that is not sent, and queues it again in front, so
// the turn's end leaves it undelivered and the caller queues it as a follow-up.
func (s *Session) takeBackSteers(texts []string) error {
	if len(texts) == 0 {
		return nil
	}
	if err := s.conv.DropFromAnswer(len(texts)); err != nil {
		return err
	}
	s.steers.putBack(texts)
	return nil
}

// recordSteers records each steer joinSteers added as user.steer, caused by the turn's user.message.
func (s *Session) recordSteers(texts []string, cause int64) error {
	for _, t := range texts {
		if _, err := s.record(proto.EvUserSteer, cause, proto.UserSteer{Content: []proto.ContentBlock{proto.Text(t)}}); err != nil {
			return err
		}
	}
	return nil
}
