package loop

import (
	"slices"
	"sync"

	"github.com/townsendmerino/tack/internal/proto"
)

// steerQueue holds steering sent to a session (Session.Steer) until its running turn reaches a request boundary. It is
// safe for concurrent use: the core adds from a client's call while the turn's goroutine drains.
type steerQueue struct {
	mu    sync.Mutex
	texts []string
}

// Steer queues text for the running turn (DESIGN §6.3, "Steering"). It enters at the next request boundary, as that
// request goes out: after the tool results that answer the response before it, in the same user message, recorded as
// user.steer. Steering the turn ends before delivering (no next request) is the caller's to take back (TakeSteers). Safe
// to call from any goroutine.
func (s *Session) Steer(text string) {
	s.steers.mu.Lock()
	s.steers.texts = append(s.steers.texts, text)
	s.steers.mu.Unlock()
}

// TakeSteers removes and returns the steering not yet delivered, in the order it was sent.
func (s *Session) TakeSteers() []string {
	s.steers.mu.Lock()
	defer s.steers.mu.Unlock()
	t := s.steers.texts
	s.steers.texts = nil
	return t
}

// joinSteers adds each queued steer to the tool answer that ends the conversation and returns their texts, not yet
// recorded (recordSteers records them once the request is certain to go out; takeBackSteers undoes them). With no answer
// to join (the turn's first request, or a compaction that took the answer away) the steering stays queued, in order,
// for the next boundary or the caller.
func (s *Session) joinSteers() ([]string, error) {
	texts := s.TakeSteers()
	if len(texts) == 0 {
		return nil, nil
	}
	if !s.conv.EndsWithAnswer() {
		s.requeueSteers(texts)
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
	s.requeueSteers(texts)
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

func (s *Session) requeueSteers(texts []string) {
	s.steers.mu.Lock()
	s.steers.texts = append(slices.Clone(texts), s.steers.texts...)
	s.steers.mu.Unlock()
}
