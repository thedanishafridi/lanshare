//go:build windows

package syncstate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DefaultMaxConcurrentSends bounds simultaneous send-direction workers when no limit is given.
const DefaultMaxConcurrentSends = 3

var (
	// ErrSemaphoreUnderflow is returned if Release is called when no permit is held.
	ErrSemaphoreUnderflow = errors.New("send semaphore underflow: release without acquire")
	// ErrSemaphoreClosed is returned by Acquire and Release after Close.
	ErrSemaphoreClosed = errors.New("send semaphore closed")
)

var (
	kernel32              = windows.NewLazySystemDLL("kernel32.dll")
	procCreateSemaphoreW  = kernel32.NewProc("CreateSemaphoreW")
	procReleaseSemaphoreW = kernel32.NewProc("ReleaseSemaphore")
)

// SendSemaphore is a counting Win32 semaphore kernel object gating every send-direction
// worker (both serving an incoming PULL_REQ and initiating an outbound PUSH). Acquire is
// WaitForSingleObject / WaitForMultipleObjects on the semaphore handle and Release is
// ReleaseSemaphore, so the kernel, not a Go channel, bounds the number of concurrent sends.
// A semaphore created with a name (see NewNamedSendSemaphore) is shared by every process
// that opens the same name and shows up as a named kernel object.
type SendSemaphore struct {
	name     string
	limit    int
	initErr  error
	sem      windows.Handle
	closeEvt windows.Handle // manual-reset event signalled by Close to wake blocked waiters
	held     atomic.Int32   // permits held through this handle; backs InUse and underflow checks
	closed   atomic.Bool
	mu       sync.RWMutex // readers: in-flight Acquire/Release; writer: Close
}

// NewSendSemaphore constructs an unnamed SendSemaphore with the given concurrency limit.
// If limit <= 0, DefaultMaxConcurrentSends is used. If the kernel refuses to create the
// object, every Acquire returns that error.
func NewSendSemaphore(limit int) *SendSemaphore {
	s, err := NewNamedSendSemaphore("", limit)
	if err != nil {
		return &SendSemaphore{limit: normalizeLimit(limit), initErr: err}
	}
	return s
}

// NewNamedSendSemaphore creates or opens the kernel semaphore called name. Every process that
// passes the same name shares one permit pool. An empty name creates an unnamed semaphore.
// If limit <= 0, DefaultMaxConcurrentSends is used. When the name already exists, the
// capacity of the existing object wins.
func NewNamedSendSemaphore(name string, limit int) (*SendSemaphore, error) {
	limit = normalizeLimit(limit)
	var namePtr *uint16
	if name != "" {
		p, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return nil, fmt.Errorf("semaphore name %q: %w", name, err)
		}
		namePtr = p
	}
	h, _, callErr := procCreateSemaphoreW.Call(0, uintptr(limit), uintptr(limit), uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		return nil, fmt.Errorf("CreateSemaphoreW(%q): %w", name, callErr)
	}
	evt, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(windows.Handle(h))
		return nil, fmt.Errorf("create semaphore close event: %w", err)
	}
	return &SendSemaphore{name: name, limit: limit, sem: windows.Handle(h), closeEvt: evt}, nil
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return DefaultMaxConcurrentSends
	}
	return limit
}

// Name returns the kernel object name, or "" for an unnamed semaphore.
func (s *SendSemaphore) Name() string { return s.name }

// Acquire blocks until a send permit is available or ctx is cancelled.
func (s *SendSemaphore) Acquire(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.initErr != nil {
		return s.initErr
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed.Load() {
		return ErrSemaphoreClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	ok, err := s.waitSemaphore(0)
	if err != nil {
		return err
	}
	if ok {
		s.held.Add(1)
		return nil
	}

	handles := []windows.Handle{s.sem, s.closeEvt}
	if done := ctx.Done(); done != nil {
		cancelEvt, err := windows.CreateEvent(nil, 1, 0, nil)
		if err != nil {
			return fmt.Errorf("create cancel event: %w", err)
		}
		stop := make(chan struct{})
		exited := make(chan struct{})
		defer func() {
			close(stop)
			<-exited
			_ = windows.CloseHandle(cancelEvt)
		}()
		go func() {
			defer close(exited)
			select {
			case <-done:
				_ = windows.SetEvent(cancelEvt)
			case <-stop:
			}
		}()
		handles = append(handles, cancelEvt)
	}

	idx, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
	if err != nil {
		return fmt.Errorf("WaitForMultipleObjects: %w", err)
	}
	switch idx {
	case windows.WAIT_OBJECT_0:
		s.held.Add(1)
		return nil
	case windows.WAIT_OBJECT_0 + 1:
		return ErrSemaphoreClosed
	case windows.WAIT_OBJECT_0 + 2:
		return ctx.Err()
	default:
		return fmt.Errorf("WaitForMultipleObjects: unexpected result %#x", idx)
	}
}

// TryAcquire attempts to acquire a send permit without blocking.
func (s *SendSemaphore) TryAcquire() bool {
	if s.initErr != nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed.Load() {
		return false
	}
	ok, err := s.waitSemaphore(0)
	if err != nil || !ok {
		return false
	}
	s.held.Add(1)
	return true
}

// waitSemaphore waits on the semaphore handle for at most ms milliseconds.
func (s *SendSemaphore) waitSemaphore(ms uint32) (bool, error) {
	ev, err := windows.WaitForSingleObject(s.sem, ms)
	if err != nil {
		return false, fmt.Errorf("WaitForSingleObject: %w", err)
	}
	switch ev {
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, nil
	default:
		return false, fmt.Errorf("WaitForSingleObject: unexpected result %#x", ev)
	}
}

// Release frees one held send permit.
func (s *SendSemaphore) Release() error {
	if s.initErr != nil {
		return s.initErr
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed.Load() {
		return ErrSemaphoreClosed
	}
	for {
		cur := s.held.Load()
		if cur <= 0 {
			return ErrSemaphoreUnderflow
		}
		if s.held.CompareAndSwap(cur, cur-1) {
			break
		}
	}
	r, _, callErr := procReleaseSemaphoreW.Call(uintptr(s.sem), 1, 0)
	if r == 0 {
		s.held.Add(1)
		return fmt.Errorf("ReleaseSemaphore: %w", callErr)
	}
	return nil
}

// InUse returns the number of permits currently held through this semaphore handle.
func (s *SendSemaphore) InUse() int {
	return int(s.held.Load())
}

// Capacity returns the maximum number of concurrent send permits requested at creation.
func (s *SendSemaphore) Capacity() int {
	return s.limit
}

// Close wakes any blocked Acquire with ErrSemaphoreClosed and closes the kernel handles.
// The kernel object itself disappears once every process has closed its handle. Close is
// idempotent.
func (s *SendSemaphore) Close() error {
	if s.initErr != nil {
		return nil
	}
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	_ = windows.SetEvent(s.closeEvt)
	s.mu.Lock()
	defer s.mu.Unlock()
	semErr := windows.CloseHandle(s.sem)
	evtErr := windows.CloseHandle(s.closeEvt)
	return errors.Join(semErr, evtErr)
}

// SendSemaphoreName returns the kernel object name for the send semaphore of the node with the
// given peer ID. The Local\ prefix keeps it in the session namespace, and any backslash in the
// ID is replaced because a backslash in an object name is a namespace delimiter.
func SendSemaphoreName(peerID string) string {
	return `Local\lanshare-send-` + strings.ReplaceAll(peerID, `\`, "_")
}
