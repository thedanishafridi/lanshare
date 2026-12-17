package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"lanshare/internal/config"
)

// DefaultShutdownTimeout bounds graceful shutdown before logging a timeout.
const DefaultShutdownTimeout = 5 * time.Second

// ShutdownHooks defines the ordered cleanup callbacks executed during graceful shutdown:
//  1. StopHTTP    (stop local Web UI HTTP server & close SSE streams)
//  2. StopUDP     (stop UDP broadcast discovery & listener)
//  3. StopTCP     (close TCP control listener)
//  4. CancelCtx   (cancel active node/worker contexts)
//  5. StopWorkers (graceful stdin/cancel -> Kill escalation -> Job Object close)
//  6. WaitGroup   (wait for all tracked background goroutines)
//  7. Cleanup     (remove runtime.json and release remaining handles)
type ShutdownHooks struct {
	StopHTTP    func(ctx context.Context) error
	StopUDP     func(ctx context.Context) error
	StopTCP     func(ctx context.Context) error
	StopWorkers func(ctx context.Context) error
	Cleanup     func(ctx context.Context) error
}

// WatchSignals returns a signal-aware context triggered by SIGINT, SIGTERM, and Windows Ctrl+C.
func WatchSignals(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

// Coordinator manages active contexts, background goroutine WaitGroup tracking,
// and deterministic ordered graceful shutdown with pid/ppid structured logging.
type Coordinator struct {
	logger *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu           sync.Mutex
	hooks        ShutdownHooks
	shutdownOnce sync.Once
	shutdownErr  error
}

// NewCoordinator constructs a Coordinator rooted at parent.
func NewCoordinator(parent context.Context, logger *slog.Logger) *Coordinator {
	if parent == nil {
		parent = context.Background()
	}
	if logger == nil {
		logger = config.NewLogger(slog.LevelInfo)
	}
	ctx, cancel := context.WithCancel(parent)
	return &Coordinator{
		logger: logger,
		ctx:    ctx,
		cancel: cancel,
	}
}

// Context returns the coordinator's active context (cancelled during Shutdown).
func (c *Coordinator) Context() context.Context {
	return c.ctx
}

// SetHooks registers or replaces the ordered shutdown hooks.
func (c *Coordinator) SetHooks(hooks ShutdownHooks) {
	c.mu.Lock()
	c.hooks = hooks
	c.mu.Unlock()
}

// SetStopHTTP sets or updates the HTTP stop hook (for incremental web server wiring).
func (c *Coordinator) SetStopHTTP(fn func(ctx context.Context) error) {
	c.mu.Lock()
	c.hooks.StopHTTP = fn
	c.mu.Unlock()
}

// Go runs fn in a goroutine tracked by the coordinator's sync.WaitGroup.
func (c *Coordinator) Go(name string, fn func(ctx context.Context)) {
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		fn(c.ctx)
	}()
}

// WaitGroup returns the underlying sync.WaitGroup for components integrating directly.
func (c *Coordinator) WaitGroup() *sync.WaitGroup {
	return &c.wg
}

// Shutdown executes all shutdown phases in strict deterministic order exactly once,
// logging each step with pid and ppid via slog.
func (c *Coordinator) Shutdown(ctx context.Context) error {
	c.shutdownOnce.Do(func() {
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), DefaultShutdownTimeout)
			defer cancel()
		}

		c.mu.Lock()
		hooks := c.hooks
		c.mu.Unlock()

		pid := os.Getpid()
		ppid := os.Getppid()
		c.logger.Info("graceful shutdown initiated", "step", "start", "pid", pid, "ppid", ppid)

		var errs []error
		runStep := func(name string, fn func(context.Context) error) {
			if fn == nil {
				return
			}
			c.logger.Info("shutdown step", "step", name, "pid", pid, "ppid", ppid)
			if err := fn(ctx); err != nil {
				c.logger.Warn("shutdown step returned error", "step", name, "err", err, "pid", pid, "ppid", ppid)
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}

		// 1. Stop HTTP/SSE listener first so no new user actions start.
		runStep("stop_http", hooks.StopHTTP)

		// 2. Stop UDP discovery announcer & receiver.
		runStep("stop_udp", hooks.StopUDP)

		// 3. Stop TCP control listener.
		runStep("stop_tcp", hooks.StopTCP)

		// 4. Cancel active contexts.
		c.logger.Info("shutdown step", "step", "cancel_contexts", "pid", pid, "ppid", ppid)
		c.cancel()

		// 5. Gracefully stop & reap child workers (escalating to Kill + Job Object close).
		runStep("stop_workers", hooks.StopWorkers)

		// 6. Wait for all WaitGroup-tracked goroutines to exit.
		c.logger.Info("shutdown step", "step", "wait_goroutines", "pid", pid, "ppid", ppid)
		wgDone := make(chan struct{})
		go func() {
			defer close(wgDone)
			c.wg.Wait()
		}()
		select {
		case <-wgDone:
		case <-ctx.Done():
			c.logger.Warn("shutdown waitgroup timed out", "step", "wait_goroutines", "err", ctx.Err(), "pid", pid, "ppid", ppid)
			errs = append(errs, fmt.Errorf("wait_goroutines: %w", ctx.Err()))
		}

		// 7. Final cleanup (e.g. removing runtime.json).
		runStep("cleanup", hooks.Cleanup)

		c.logger.Info("graceful shutdown complete", "step", "done", "errors", len(errs), "pid", pid, "ppid", ppid)
		c.shutdownErr = errors.Join(errs...)
	})
	return c.shutdownErr
}
