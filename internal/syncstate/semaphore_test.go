//go:build windows

package syncstate

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestSendSemaphoreNameIsSanitized(t *testing.T) {
	got := SendSemaphoreName(`a\b`)
	if got != `Local\lanshare-send-a_b` {
		t.Fatalf("SendSemaphoreName = %q", got)
	}
}

// Two handles opened on the same name must share one permit pool: only a kernel object can do that.
func TestNamedSendSemaphoreSharesPermitsAcrossHandles(t *testing.T) {
	name := SendSemaphoreName(fmt.Sprintf("test-shared-%d", time.Now().UnixNano()))
	a, err := NewNamedSendSemaphore(name, 2)
	if err != nil {
		t.Fatalf("open a: %v", err)
	}
	defer a.Close()
	b, err := NewNamedSendSemaphore(name, 2)
	if err != nil {
		t.Fatalf("open b: %v", err)
	}
	defer b.Close()

	if !a.TryAcquire() || !b.TryAcquire() {
		t.Fatal("expected one permit from each handle")
	}
	if a.TryAcquire() || b.TryAcquire() {
		t.Fatal("pool of 2 must be exhausted across both handles")
	}
	if a.InUse() != 1 || b.InUse() != 1 {
		t.Fatalf("per-handle InUse = %d/%d, want 1/1", a.InUse(), b.InUse())
	}
	if err := a.Release(); err != nil {
		t.Fatalf("a.Release: %v", err)
	}
	if !b.TryAcquire() {
		t.Fatal("permit released through a must be acquirable through b")
	}
}

func TestSendSemaphoreReleaseWithoutAcquireUnderflows(t *testing.T) {
	sem := NewSendSemaphore(1)
	defer sem.Close()
	if err := sem.Release(); !errors.Is(err, ErrSemaphoreUnderflow) {
		t.Fatalf("Release without Acquire = %v, want ErrSemaphoreUnderflow", err)
	}
}

func TestSendSemaphoreCloseWakesBlockedAcquire(t *testing.T) {
	sem := NewSendSemaphore(1)
	if err := sem.Acquire(context.Background()); err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- sem.Acquire(context.Background()) }()

	time.Sleep(50 * time.Millisecond)
	if err := sem.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrSemaphoreClosed) {
			t.Fatalf("blocked Acquire = %v, want ErrSemaphoreClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked Acquire did not wake after Close")
	}
	if err := sem.Acquire(context.Background()); !errors.Is(err, ErrSemaphoreClosed) {
		t.Fatalf("Acquire after Close = %v, want ErrSemaphoreClosed", err)
	}
}

// TestTwoProcessSendSemaphoreContention proves the send limit is a real cross-process kernel
// semaphore: a second OS process holding every permit blocks this process.
func TestTwoProcessSendSemaphoreContention(t *testing.T) {
	name := SendSemaphoreName(fmt.Sprintf("test-two-process-%d", time.Now().UnixNano()))
	const capacity = 2

	cmd := exec.Command(os.Args[0], "-test.run=^TestSendSemaphoreHelperProcess$")
	cmd.Env = append(os.Environ(),
		"GO_WANT_SEND_SEM_HELPER=1",
		"SEND_SEM_NAME="+name,
		fmt.Sprintf("SEND_SEM_CAPACITY=%d", capacity),
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read helper HELD line: %v (stderr=%s)", err, stderr.String())
	}
	if strings.TrimSpace(line) != "HELD" {
		t.Fatalf("unexpected helper signal %q (stderr=%s)", line, stderr.String())
	}

	sem, err := NewNamedSendSemaphore(name, capacity)
	if err != nil {
		t.Fatalf("open semaphore in parent: %v", err)
	}
	defer sem.Close()

	if sem.TryAcquire() {
		t.Fatal("TryAcquire succeeded while the other process holds every permit")
	}
	shortCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := sem.Acquire(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Acquire while other process holds all permits = %v, want DeadlineExceeded", err)
	}
	if sem.InUse() != 0 {
		t.Fatalf("InUse = %d after failed Acquire, want 0", sem.InUse())
	}

	// A blocked Acquire must wake as soon as the other process releases.
	acquired := make(chan error, 1)
	go func() {
		ctx, cancelWait := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelWait()
		acquired <- sem.Acquire(ctx)
	}()
	time.Sleep(50 * time.Millisecond)
	if err := stdin.Close(); err != nil {
		t.Fatalf("close helper stdin: %v", err)
	}
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("Acquire after helper released: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Acquire did not wake after the other process released")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper exited with error: %v (stderr=%s)", err, stderr.String())
	}
	if err := sem.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
}

// TestSendSemaphoreHelperProcess is invoked as a subprocess by TestTwoProcessSendSemaphoreContention.
func TestSendSemaphoreHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SEND_SEM_HELPER") != "1" {
		return
	}
	var capacity int
	if _, err := fmt.Sscanf(os.Getenv("SEND_SEM_CAPACITY"), "%d", &capacity); err != nil {
		fmt.Fprintf(os.Stderr, "bad capacity: %v\n", err)
		os.Exit(2)
	}
	sem, err := NewNamedSendSemaphore(os.Getenv("SEND_SEM_NAME"), capacity)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper open failed: %v\n", err)
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 0; i < capacity; i++ {
		if err := sem.Acquire(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "helper Acquire %d failed: %v\n", i, err)
			os.Exit(2)
		}
	}
	fmt.Fprintln(os.Stdout, "HELD")

	_, _ = bufio.NewReader(os.Stdin).ReadBytes('\n')

	for i := 0; i < capacity; i++ {
		if err := sem.Release(); err != nil {
			fmt.Fprintf(os.Stderr, "helper Release failed: %v\n", err)
			os.Exit(3)
		}
	}
	os.Exit(0)
}
