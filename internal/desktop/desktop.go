//go:build windows

// Package desktop hands files to the Windows shell: open, show in Explorer and
// move to the Recycle Bin. It sits behind an interface so tests open no windows.
package desktop

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	// ErrOpenBlocked means the file type can run code, so it is never opened.
	ErrOpenBlocked = errors.New("this file type can run code and is not opened from LANShare")
	// ErrFileMissing means the recorded file is no longer on disk.
	ErrFileMissing = errors.New("the file is no longer there")
)

// Shell performs the actions that show something on the user's desktop.
type Shell interface {
	Open(path string) error
	Reveal(path string) error
	OpenFolder(path string) error
	// Delete removes a file; permanent reports that it did not go to the Recycle Bin.
	Delete(path string) (permanent bool, err error)
}

var blockedExt = func() map[string]bool {
	m := make(map[string]bool)
	for _, e := range strings.Fields(`exe com bat cmd ps1 psm1 psd1 vbs vbe js jse wsf wsh ws msi msp mst
		scr pif cpl hta lnk url reg jar appref-ms application gadget inf scf chm msc dll sys ocx drv
		iso img vhd vhdx msix msixbundle appx appxbundle appinstaller settingcontent-ms
		library-ms search-ms searchconnector-ms website xll xlam docm dotm xlsm xltm pptm potm ppam
		py pyw sh ade adp mde accde diagcab theme themepack`) {
		m["."+e] = true
	}
	return m
}()

// CanOpen reports whether the file may be opened directly: it has an extension
// and that extension cannot run code.
func CanOpen(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimRight(path, ". ")))
	return ext != "" && !blockedExt[ext]
}

// Windows is the real shell.
type Windows struct{}

// Open launches the file with its associated program.
func (Windows) Open(path string) error {
	if !CanOpen(path) {
		return ErrOpenBlocked
	}
	verb, _ := windows.UTF16PtrFromString("open")
	file, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}

// Reveal opens Explorer with the file selected.
func (Windows) Reveal(path string) error {
	// Explorer parses its own command line; Go's quoting would break /select.
	// Windows paths cannot contain a double quote.
	return explorer(`/select,"` + path + `"`)
}

// OpenFolder opens a directory in Explorer.
func (Windows) OpenFolder(path string) error {
	return explorer(`"` + path + `"`)
}

func explorer(args string) error {
	root, err := windows.GetWindowsDirectory()
	if err != nil {
		return err
	}
	exe := filepath.Join(root, "explorer.exe")
	cmd := exec.Command(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + exe + `" ` + args}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start explorer: %w", err)
	}
	// Explorer exits non-zero even on success.
	go func() { _ = cmd.Wait() }()
	return nil
}

// shFileOpStruct matches SHFILEOPSTRUCTW on 64-bit Windows.
type shFileOpStruct struct {
	hwnd                 uintptr
	wFunc                uint32
	pFrom                *uint16
	pTo                  *uint16
	fFlags               uint16
	fAnyOperationAborted int32
	hNameMappings        uintptr
	lpszProgressTitle    *uint16
}

var shFileOperation = windows.NewLazySystemDLL("shell32.dll").NewProc("SHFileOperationW")

// Delete moves the file to the Recycle Bin.
func (Windows) Delete(path string) (bool, error) {
	// The 32-bit struct is byte-packed, which Go cannot express.
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return true, os.Remove(path)
	}
	from, err := windows.UTF16FromString(path)
	if err != nil {
		return false, err
	}
	from = append(from, 0) // the list is double-NUL terminated
	const (
		foDelete          = 0x3
		fofSilent         = 0x4
		fofNoConfirmation = 0x10
		fofAllowUndo      = 0x40
		fofNoErrorUI      = 0x400
		fofWantNukeWarn   = 0x4000 // ask rather than destroy when a file cannot be recycled
	)
	op := shFileOpStruct{
		wFunc:  foDelete,
		pFrom:  &from[0],
		fFlags: fofSilent | fofNoConfirmation | fofAllowUndo | fofNoErrorUI | fofWantNukeWarn,
	}
	ret, _, _ := shFileOperation.Call(uintptr(unsafe.Pointer(&op)))
	if ret != 0 || op.fAnyOperationAborted != 0 {
		return false, fmt.Errorf("move to Recycle Bin failed (code %#x)", ret)
	}
	return false, nil
}
