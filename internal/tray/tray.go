//go:build windows

// Package tray puts LANShare in the Windows notification area: an icon that opens the page,
// a menu with ghost mode and quit, and notifications for incoming files.
package tray

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The art is the page's own bee and ghost, one set per taskbar colour.
var (
	//go:embed icons/bee-ink.png
	beeInk []byte
	//go:embed icons/bee-paper.png
	beePaper []byte
	//go:embed icons/ghost-ink.png
	ghostInk []byte
	//go:embed icons/ghost-paper.png
	ghostPaper []byte
)

const (
	wmDestroy       = 0x0002
	wmEndSession    = 0x0016
	wmSettingChange = 0x001A
	wmLButtonUp     = 0x0202
	wmRButtonUp     = 0x0205
	wmContextMenu   = 0x007B
	balloonClicked  = 0x0405 // NIN_BALLOONUSERCLICK
	wmIcon          = 0x8001 // WM_APP+1: the icon was used
	wmRefresh       = 0x8002 // state changed on another goroutine
	wmNotify        = 0x8003 // a notification is queued
	wmOpen          = 0x8004 // a second copy was started
	wmStop          = 0x8005

	nimAdd, nimModify, nimDelete                      = 0, 1, 2
	nifMessage, nifIcon, nifTip, nifInfo              = 0x1, 0x2, 0x4, 0x10
	niifUser, niifLargeIcon                           = 0x4, 0x20
	mfString, mfChecked, mfSeparator                  = 0x0, 0x8, 0x800
	tpmRightButton, tpmNoNotify, tpmReturnCmd         = 0x2, 0x80, 0x100
	cmdOpen, cmdGhost, cmdQuit                uintptr = 1, 2, 3
	smCxSmIcon, smCxIcon                              = 49, 11

	className = "LANShareTray"
)

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")
	kernel  = windows.NewLazySystemDLL("kernel32.dll")

	pRegisterClass     = user32.NewProc("RegisterClassExW")
	pCreateWindow      = user32.NewProc("CreateWindowExW")
	pDestroyWindow     = user32.NewProc("DestroyWindow")
	pDefWindowProc     = user32.NewProc("DefWindowProcW")
	pGetMessage        = user32.NewProc("GetMessageW")
	pTranslateMessage  = user32.NewProc("TranslateMessage")
	pDispatchMessage   = user32.NewProc("DispatchMessageW")
	pPostMessage       = user32.NewProc("PostMessageW")
	pPostQuitMessage   = user32.NewProc("PostQuitMessage")
	pRegisterMessage   = user32.NewProc("RegisterWindowMessageW")
	pFindWindow        = user32.NewProc("FindWindowW")
	pCreateIcon        = user32.NewProc("CreateIconFromResourceEx")
	pDestroyIcon       = user32.NewProc("DestroyIcon")
	pGetSystemMetrics  = user32.NewProc("GetSystemMetrics")
	pCreatePopupMenu   = user32.NewProc("CreatePopupMenu")
	pAppendMenu        = user32.NewProc("AppendMenuW")
	pSetDefaultItem    = user32.NewProc("SetMenuDefaultItem")
	pTrackPopupMenu    = user32.NewProc("TrackPopupMenu")
	pDestroyMenu       = user32.NewProc("DestroyMenu")
	pGetCursorPos      = user32.NewProc("GetCursorPos")
	pSetForeground     = user32.NewProc("SetForegroundWindow")
	pAllowForeground   = user32.NewProc("AllowSetForegroundWindow")
	pGetForeground     = user32.NewProc("GetForegroundWindow")
	pGetWindowText     = user32.NewProc("GetWindowTextW")
	pSetDPIAware       = user32.NewProc("SetProcessDPIAware")
	pNotifyIcon        = shell32.NewProc("Shell_NotifyIconW")
	pConsoleProcesses  = kernel.NewProc("GetConsoleProcessList")
	pFreeConsole       = kernel.NewProc("FreeConsole")
	errAlreadyAttached = errors.New("tray already running in this process")
)

// notifyIconData matches NOTIFYICONDATAW.
type notifyIconData struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

type wndClassEx struct {
	cbSize, style                      uint32
	lpfnWndProc                        uintptr
	cbClsExtra, cbWndExtra             int32
	hInstance, hIcon, hCursor, hbrBack uintptr
	lpszMenuName, lpszClassName        *uint16
	hIconSm                            uintptr
}

type point struct{ x, y int32 }

type message struct {
	hwnd           uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	pt             point
	private        uint32
}

// Options says what the icon does. Callbacks run on their own goroutine.
type Options struct {
	DataDir string
	Name    string
	Ghost   bool
	OnOpen  func()
	OnGhost func(on bool)
	OnQuit  func()
}

// Tray is a running notification area icon.
type Tray struct {
	opts Options

	mu     sync.Mutex
	name   string
	ghost  bool
	notes  [][2]string
	hwnd   uintptr
	closed bool

	icon, balloon  uintptr
	taskbarCreated uint32
	done           chan struct{}
}

var (
	currentMu sync.Mutex
	current   *Tray
	proc      = sync.OnceValue(func() uintptr { return windows.NewCallback(wndProc) })
)

// Start shows the icon. It runs on its own locked OS thread until Close.
func Start(opts Options) (*Tray, error) {
	t := &Tray{opts: opts, name: opts.Name, ghost: opts.Ghost, done: make(chan struct{})}
	currentMu.Lock()
	if current != nil {
		currentMu.Unlock()
		return nil, errAlreadyAttached
	}
	current = t
	currentMu.Unlock()

	ready := make(chan error, 1)
	go t.run(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Tray) run(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(t.done)
	defer func() {
		currentMu.Lock()
		current = nil
		currentMu.Unlock()
	}()

	_, _, _ = pSetDPIAware.Call()
	class := utf16(className)
	wc := wndClassEx{lpfnWndProc: proc(), lpszClassName: class}
	wc.cbSize = uint32(unsafe.Sizeof(wc))
	// A second Start in one process finds the class registered already, which is fine.
	if atom, _, err := pRegisterClass.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 && !errors.Is(err, windows.ERROR_CLASS_ALREADY_EXISTS) {
		ready <- fmt.Errorf("register tray window: %w", err)
		return
	}
	created, _, _ := pRegisterMessage.Call(uintptr(unsafe.Pointer(utf16("TaskbarCreated"))))
	t.taskbarCreated = uint32(created)

	hwnd, _, err := pCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(utf16(windowTitle(t.opts.DataDir)))),
		0, 0, 0, 0, 0, 0, 0, 0, 0)
	if hwnd == 0 {
		ready <- fmt.Errorf("create tray window: %w", err)
		return
	}
	t.mu.Lock()
	t.hwnd = hwnd
	t.mu.Unlock()
	// Explorer may not be up yet at sign-in; TaskbarCreated adds the icon then.
	t.show(nimAdd)
	ready <- nil

	var m message
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		_, _, _ = pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = pDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func wndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	currentMu.Lock()
	t := current
	currentMu.Unlock()
	if t == nil {
		r, _, _ := pDefWindowProc.Call(hwnd, msg, wParam, lParam)
		return r
	}
	switch uint32(msg) {
	case wmIcon:
		switch uint32(lParam) & 0xffff {
		case wmLButtonUp, balloonClicked:
			go t.opts.OnOpen()
		case wmRButtonUp, wmContextMenu:
			t.menu(hwnd)
		}
		return 0
	case wmOpen:
		go t.opts.OnOpen()
		return 0
	case wmRefresh, wmSettingChange:
		t.show(nimModify)
		return 0
	case wmNotify:
		t.flush()
		return 0
	case wmStop:
		_, _, _ = pDestroyWindow.Call(hwnd)
		return 0
	case wmEndSession:
		if wParam != 0 {
			go t.opts.OnQuit()
		}
		return 0
	case wmDestroy:
		d := t.data(0)
		_, _, _ = pNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&d)))
		_, _, _ = pPostQuitMessage.Call(0)
		return 0
	case t.taskbarCreated:
		t.show(nimAdd) // Explorer restarted and forgot every icon
		return 0
	}
	r, _, _ := pDefWindowProc.Call(hwnd, msg, wParam, lParam)
	return r
}

func (t *Tray) data(flags uint32) notifyIconData {
	d := notifyIconData{hWnd: t.hwnd, uID: 1, uFlags: flags, uCallbackMessage: wmIcon, hIcon: t.icon}
	d.cbSize = uint32(unsafe.Sizeof(d))
	return d
}

// show adds or updates the icon for the current state and taskbar colour.
func (t *Tray) show(op uintptr) {
	t.mu.Lock()
	name, ghost := t.name, t.ghost
	t.mu.Unlock()

	art := map[[2]bool][]byte{
		{false, false}: beePaper, {false, true}: beeInk,
		{true, false}: ghostPaper, {true, true}: ghostInk,
	}[[2]bool{ghost, lightTaskbar()}]
	oldIcon, oldBalloon := t.icon, t.balloon
	t.icon, t.balloon = loadIcon(art, metric(smCxSmIcon)), loadIcon(art, metric(smCxIcon))

	d := t.data(nifMessage | nifIcon | nifTip)
	tip := name + " on LANShare"
	if ghost {
		tip = "LANShare is hidden (ghost mode)"
	}
	copyText(d.szTip[:], tip)
	_, _, _ = pNotifyIcon.Call(op, uintptr(unsafe.Pointer(&d)))
	for _, h := range []uintptr{oldIcon, oldBalloon} {
		if h != 0 {
			_, _, _ = pDestroyIcon.Call(h)
		}
	}
}

func (t *Tray) flush() {
	t.mu.Lock()
	notes := t.notes
	t.notes = nil
	t.mu.Unlock()
	for _, n := range notes {
		d := t.data(nifInfo)
		copyText(d.szInfoTitle[:], n[0])
		copyText(d.szInfo[:], n[1])
		d.dwInfoFlags = niifUser | niifLargeIcon
		d.hBalloonIcon = t.balloon
		_, _, _ = pNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&d)))
	}
}

func (t *Tray) menu(hwnd uintptr) {
	h, _, _ := pCreatePopupMenu.Call()
	if h == 0 {
		return
	}
	defer func() { _, _, _ = pDestroyMenu.Call(h) }()
	t.mu.Lock()
	ghost := t.ghost
	t.mu.Unlock()
	add := func(flags, id uintptr, text string) {
		_, _, _ = pAppendMenu.Call(h, flags, id, uintptr(unsafe.Pointer(utf16(text))))
	}
	check := uintptr(mfString)
	if ghost {
		check |= mfChecked
	}
	add(mfString, cmdOpen, "Open LANShare")
	add(check, cmdGhost, "Ghost mode")
	add(mfSeparator, 0, "")
	add(mfString, cmdQuit, "Quit")
	_, _, _ = pSetDefaultItem.Call(h, cmdOpen, 0)

	var p point
	_, _, _ = pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	// Without the foreground the menu would stay open after a click elsewhere.
	_, _, _ = pSetForeground.Call(hwnd)
	cmd, _, _ := pTrackPopupMenu.Call(h, tpmRightButton|tpmNoNotify|tpmReturnCmd, uintptr(p.x), uintptr(p.y), 0, hwnd, 0)
	switch cmd {
	case cmdOpen:
		go t.opts.OnOpen()
	case cmdGhost:
		go t.opts.OnGhost(!ghost)
	case cmdQuit:
		go t.opts.OnQuit()
	}
}

func (t *Tray) post(msg uintptr) {
	t.mu.Lock()
	hwnd, closed := t.hwnd, t.closed
	t.mu.Unlock()
	if hwnd != 0 && !closed {
		_, _, _ = pPostMessage.Call(hwnd, msg, 0, 0)
	}
}

// Update shows a new device name or ghost mode.
func (t *Tray) Update(name string, ghost bool) {
	t.mu.Lock()
	t.name, t.ghost = name, ghost
	t.mu.Unlock()
	t.post(wmRefresh)
}

// Notify shows a Windows notification. Clicking it opens the page.
func (t *Tray) Notify(title, text string) {
	t.mu.Lock()
	t.notes = append(t.notes, [2]string{title, text})
	t.mu.Unlock()
	t.post(wmNotify)
}

// Close removes the icon and waits for its thread to finish.
func (t *Tray) Close() {
	t.post(wmStop)
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	<-t.done
}

// Claim makes this process the one copy for dataDir, and reports false when another already is.
// Windows releases the claim when the process ends, however it ends.
func Claim(dataDir string) bool {
	h, err := windows.CreateMutex(nil, false, utf16(`Local\`+windowTitle(dataDir)))
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(h)
		return false
	}
	return true
}

// OpenRunning asks the copy already running on dataDir to open its page, and reports whether there is one.
func OpenRunning(dataDir string) bool {
	hwnd, _, _ := pFindWindow.Call(uintptr(unsafe.Pointer(utf16(className))), uintptr(unsafe.Pointer(utf16(windowTitle(dataDir)))))
	if hwnd == 0 {
		return false
	}
	// This process was just started by the user, so it may hand the foreground on.
	const anyProcess = 0xffffffff
	_, _, _ = pAllowForeground.Call(anyProcess)
	ok, _, _ := pPostMessage.Call(hwnd, wmOpen, 0, 0)
	return ok != 0
}

// PageInFront reports whether the user is looking at the LANShare page already.
func PageInFront() bool {
	hwnd, _, _ := pGetForeground.Call()
	if hwnd == 0 {
		return false
	}
	var buf [256]uint16
	_, _, _ = pGetWindowText.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	title := windows.UTF16ToString(buf[:])
	return strings.HasPrefix(title, "LANShare") || strings.Contains(title, ") LANShare")
}

// OwnConsole reports whether Windows opened a console just for this process, which is what a
// double-click does. From a terminal the shell is attached to it as well.
func OwnConsole() bool {
	var pids [2]uint32
	n, _, _ := pConsoleProcesses.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n == 1
}

// DropConsole lets go of the console window, closing it when nothing else uses it.
func DropConsole() { _, _, _ = pFreeConsole.Call() }

// OpenURL opens the user's browser.
func OpenURL(url string) error {
	return windows.ShellExecute(0, utf16("open"), utf16(url), nil, nil, windows.SW_SHOWNORMAL)
}

// Alert shows a message box, for failures when there is no terminal to print to.
func Alert(text string) {
	const mbIconError = 0x10
	_, _ = windows.MessageBox(0, utf16(text), utf16("LANShare"), mbIconError)
}

func windowTitle(dataDir string) string {
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	sum := sha256.Sum256([]byte(strings.ToLower(dataDir)))
	return "LANShare tray " + hex.EncodeToString(sum[:8])
}

func lightTaskbar() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("SystemUsesLightTheme")
	return err == nil && v == 1
}

func metric(i uintptr) uintptr {
	v, _, _ := pGetSystemMetrics.Call(i)
	return v
}

func loadIcon(png []byte, size uintptr) uintptr {
	h, _, _ := pCreateIcon.Call(uintptr(unsafe.Pointer(&png[0])), uintptr(len(png)), 1, 0x00030000, size, size, 0)
	return h
}

// utf16 is for our own strings, which hold no NUL; anything else becomes empty.
func utf16(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		p, _ = windows.UTF16PtrFromString("")
	}
	return p
}

// copyText fills a fixed buffer, cutting on a character and leaving the closing NUL.
func copyText(dst []uint16, s string) {
	n := 0
	for _, r := range strings.ReplaceAll(s, "\x00", "") {
		u := windows.StringToUTF16(string(r))
		u = u[:len(u)-1]
		if n+len(u) >= len(dst) {
			break
		}
		n += copy(dst[n:], u)
	}
	dst[n] = 0
}
