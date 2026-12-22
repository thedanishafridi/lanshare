//go:build windows

package tray

import (
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestNotifyIconDataMatchesWindows(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit layout")
	}
	if got := unsafe.Sizeof(notifyIconData{}); got != 976 {
		t.Fatalf("NOTIFYICONDATAW is %d bytes, want 976", got)
	}
}

func TestCopyTextCutsOnACharacter(t *testing.T) {
	buf := make([]uint16, 4)
	copyText(buf, "ab\U0001F41Dc") // the bee takes two units and doesn't fit
	if got := windows.UTF16ToString(buf); got != "ab" {
		t.Fatalf("got %q", got)
	}
}

func TestSecondCopyOpensTheFirst(t *testing.T) {
	dir := t.TempDir()
	if OpenRunning(dir) {
		t.Fatal("found a copy before one was started")
	}
	opened := make(chan struct{}, 1)
	tr, err := Start(Options{DataDir: dir, Name: "Test", OnOpen: func() { opened <- struct{}{} }, OnGhost: func(bool) {}, OnQuit: func() {}})
	if err != nil {
		t.Skipf("no desktop to put an icon on: %v", err)
	}
	if !OpenRunning(dir) {
		t.Error("the running copy wasn't found")
	}
	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		t.Error("the running copy never opened its page")
	}
	if OpenRunning(t.TempDir()) {
		t.Error("a copy on another data folder counted as this one")
	}
	tr.Update("Renamed", true)
	tr.Close()
	if OpenRunning(dir) {
		t.Error("still found after Close")
	}
}
