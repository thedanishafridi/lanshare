package syncstate

import (
	"context"
	"errors"
)

// DefaultMaxConcurrentSends bounds simultaneous send-direction workers when no limit is given.
const DefaultMaxConcurrentSends = 3

var (
	// ErrSemaphoreUnderflow is returned if Release is called when no permit is held.
	ErrSemaphoreUnderflow = errors.New("send semaphore underflow: release without acquire")
)

// SendSemaphore is a channel-based counting semaphore gating every send-direction
// worker (both serving an incoming PULL_REQ and initiating an outbound PUSH).
type SendSemaphore struct {
	sem chan struct{}
}

// NewSendSemaphore constructs a SendSemaphore with the given concurrency limit.
// If limit <= 0, DefaultMaxConcurrentSends is used.
func NewSendSemaphore(limit int) *SendSemaphore {
	if limit <= 0 {
		limit = DefaultMaxConcurrentSends
	}
	return &SendSemaphore{
		sem: make(chan struct{}, limit),
	}
}

// Acquire blocks until a send permit is available or ctx is cancelled.
func (s *SendSemaphore) Acquire(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TryAcquire attempts to acquire a send permit without blocking.
func (s *SendSemaphore) TryAcquire() bool {
	select {
	case s.sem <- struct{}{}:
		return true
	default:
		return false
	}
}

// Release frees one held send permit.
func (s *SendSemaphore) Release() error {
	select {
	case <-s.sem:
		return nil
	default:
		return ErrSemaphoreUnderflow
	}
}

// InUse returns the number of currently acquired permits.
func (s *SendSemaphore) InUse() int {
	return len(s.sem)
}

// Capacity returns the maximum number of concurrent send permits.
func (s *SendSemaphore) Capacity() int {
	return cap(s.sem)
}
