package lifecycle

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"lanshare/internal/config"
)

func TestCoordinatorShutdownOrderingAndSlogPIDPPID(t *testing.T) {
	var logMu sync.Mutex
	var logBuf bytes.Buffer
	w := writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logBuf.Write(p)
	})
	logger := config.NewLoggerWithWriter(w, slog.LevelInfo)

	coord := NewCoordinator(context.Background(), logger)

	var orderMu sync.Mutex
	var order []string
	record := func(step string) {
		orderMu.Lock()
		order = append(order, step)
		orderMu.Unlock()
	}

	bgStarted := make(chan struct{})
	coord.Go("background-worker", func(ctx context.Context) {
		close(bgStarted)
		<-ctx.Done()
		record("bg_exited")
	})
	<-bgStarted

	coord.SetHooks(ShutdownHooks{
		StopHTTP: func(ctx context.Context) error {
			record("stop_http")
			return nil
		},
		StopUDP: func(ctx context.Context) error {
			record("stop_udp")
			return nil
		},
		StopTCP: func(ctx context.Context) error {
			record("stop_tcp")
			return nil
		},
		StopWorkers: func(ctx context.Context) error {
			if coord.Context().Err() == nil {
				t.Error("expected active context to be cancelled before StopWorkers")
			}
			record("stop_workers")
			return nil
		},
		Cleanup: func(ctx context.Context) error {
			record("cleanup")
			return nil
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Call Shutdown twice to verify idempotency.
	if err := coord.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown(1) error: %v", err)
	}
	if err := coord.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown(2) error: %v", err)
	}

	orderMu.Lock()
	got := append([]string(nil), order...)
	orderMu.Unlock()

	// Exact ordering: stop_http -> stop_udp -> stop_tcp -> (cancel ctx) -> stop_workers & bg_exited -> cleanup.
	if len(got) != 6 {
		t.Fatalf("expected 6 recorded steps, got %d: %v", len(got), got)
	}
	if !reflect.DeepEqual(got[:3], []string{"stop_http", "stop_udp", "stop_tcp"}) {
		t.Fatalf("expected first 3 steps [stop_http stop_udp stop_tcp], got %v", got)
	}
	if got[5] != "cleanup" {
		t.Fatalf("expected final step to be cleanup (after WaitGroup & StopWorkers), got %v", got)
	}
	seenMiddle := map[string]bool{got[3]: true, got[4]: true}
	if !seenMiddle["stop_workers"] || !seenMiddle["bg_exited"] {
		t.Fatalf("expected stop_workers and bg_exited before cleanup, got %v", got)
	}

	// Verify slog output recorded shutdown steps with pid and ppid.
	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()

	wantPID := fmt.Sprintf("pid=%d", os.Getpid())
	wantPPID := fmt.Sprintf("ppid=%d", os.Getppid())
	for _, token := range []string{wantPID, wantPPID, "step=stop_http", "step=stop_udp", "step=stop_tcp", "step=cancel_contexts", "step=stop_workers", "step=wait_goroutines", "step=cleanup", "step=done"} {
		if !strings.Contains(logs, token) {
			t.Errorf("shutdown logs missing %q:\n%s", token, logs)
		}
	}
}

func TestWatchSignalsReturnsCancellableContext(t *testing.T) {
	ctx, stop := WatchSignals(context.Background())
	if ctx.Err() != nil {
		t.Fatalf("expected active signal context, got %v", ctx.Err())
	}
	stop()
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
