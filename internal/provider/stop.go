package provider

import (
	"context"
	"sync"
)

// StopState serializes cleanup attempts. Its zero value is ready to use.
type StopState struct {
	mu      sync.Mutex
	current *stopAttempt
	stopped bool
}

type stopAttempt struct {
	done chan struct{}
	err  error
}

// Unavailable reports whether new executions should be refused.
func (s *StopState) Unavailable() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped || s.current != nil
}

// Wait waits for an in-flight cleanup and reports whether cleanup succeeded.
func (s *StopState) Wait(ctx context.Context) (bool, error) {
	s.mu.Lock()
	attempt, stopped := s.current, s.stopped
	s.mu.Unlock()
	if attempt == nil {
		return stopped, nil
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-attempt.done:
		return attempt.err == nil, nil
	}
}

// Stop returns whether this caller performed cleanup and the outcome. Concurrent
// callers share that result, but can leave early when their own context expires.
func (s *StopState) Stop(ctx context.Context, cleanup func(context.Context) error) (bool, error) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return false, nil
	}
	if attempt := s.current; attempt != nil {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-attempt.done:
			return false, attempt.err
		}
	}
	attempt := &stopAttempt{done: make(chan struct{})}
	s.current = attempt
	s.mu.Unlock()

	attempt.err = cleanup(ctx)
	s.mu.Lock()
	s.stopped = attempt.err == nil
	s.current = nil
	close(attempt.done)
	s.mu.Unlock()
	return true, attempt.err
}
