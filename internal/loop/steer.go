package loop

import (
	"sync"

	"github.com/townsendmerino/tack/internal/proto"
)

// steerQueue holds steering sent to a session (Session.Steer) until its running turn reaches a request boundary. It is
// safe for concurrent use: the core adds from a client's call while the turn's goroutine drains.
type steerQueue struct {
	mu    sync.Mutex
	texts []string
}

// Steer queues text for the running turn (DESIGN §6.3, "Steering"). It enters at the next request boundary: after the
// tool results that answer the response before it, in the same user message, recorded as user.steer. Steering the turn
// ends before delivering is the caller's to take back (TakeSteers). Safe to call from any goroutine.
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

// deliverSteers records each queued steer as user.steer, caused by the turn's user.message, and returns their texts for
// the tool answer they join.
func (s *Session) deliverSteers(cause int64) ([]string, error) {
	texts := s.TakeSteers()
	for _, t := range texts {
		if _, err := s.record(proto.EvUserSteer, cause, proto.UserSteer{Content: []proto.ContentBlock{proto.Text(t)}}); err != nil {
			return nil, err
		}
	}
	return texts, nil
}
