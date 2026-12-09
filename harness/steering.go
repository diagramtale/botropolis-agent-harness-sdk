package harness

import (
	"errors"
	"sync"
)

// PromptID is the ID a turn's own prompt is taken in with.
const PromptID = "prompt"

// Steering takes messages into a running turn (Capabilities.Steering). The
// runtime makes one per turn and offers it messages; the harness attaches
// a writer as the turn starts and detaches it as the turn's input closes.
// Its zero value is ready.
type Steering struct {
	mu      sync.Mutex
	write   func(id string, text string) error
	written []string
}

// ErrClosed is a Steering taking no more messages.
var ErrClosed = errors.New("the turn takes no more input")

// Offer takes text into the running turn as the message id, and reports
// whether it was taken: false before the turn starts, once its input has
// closed, on a harness without steering, or when the write fails.
func (s *Steering) Offer(id string, text string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.offer(id, text) == nil
}

func (s *Steering) offer(id string, text string) error {
	if s.write == nil {
		return ErrClosed
	}
	if err := s.write(id, text); err != nil {
		return err
	}
	s.written = append(s.written, id)
	return nil
}

// Written returns the IDs of the messages taken into the turn, its prompt
// (PromptID) first.
func (s *Steering) Written() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.written...)
}

// Attach is for a harness: as its turn starts, write takes each message
// from now on, and the prompt is taken in as PromptID first.
func (s *Steering) Attach(write func(id string, text string) error, prompt string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write, s.written = write, nil
	if err := s.offer(PromptID, prompt); err != nil {
		s.write = nil
		return err
	}
	return nil
}

// Detach is for a harness: the turn takes no more messages.
func (s *Steering) Detach() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.write = nil
}

// Unanswered reports whether a message taken in is not answered by any of
// answers.
func (s *Steering) Unanswered(answers []Answer) bool {
	for _, id := range s.Written() {
		if !(Result{Answers: answers}).Answered(id) {
			return true
		}
	}
	return false
}
