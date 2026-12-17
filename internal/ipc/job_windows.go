//go:build windows

package ipc

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// JobObject wraps a Windows Job Object configured with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
// so that all assigned child worker processes are terminated by the OS kernel if the
// parent exits or crashes.
type JobObject struct {
	mu     sync.Mutex
	handle windows.Handle
	closed bool
}

// NewJobObject creates a Windows Job Object with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.
func NewJobObject() (*JobObject, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE

	_, err = windows.SetInformationJobObject(
		h,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("SetInformationJobObject(KILL_ON_JOB_CLOSE): %w", err)
	}

	return &JobObject{handle: h}, nil
}

// AssignPID attaches the process identified by pid to this JobObject.
func (j *JobObject) AssignPID(pid int) error {
	if j == nil {
		return errors.New("nil JobObject")
	}
	if pid <= 0 {
		return fmt.Errorf("invalid pid %d", pid)
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return errors.New("JobObject is closed")
	}

	procHandle, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE,
		false,
		uint32(pid),
	)
	if err != nil {
		return fmt.Errorf("OpenProcess(pid=%d): %w", pid, err)
	}
	defer windows.CloseHandle(procHandle)

	if err := windows.AssignProcessToJobObject(j.handle, procHandle); err != nil {
		return fmt.Errorf("AssignProcessToJobObject(pid=%d): %w", pid, err)
	}
	return nil
}

// Close closes the JobObject handle. Because JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE is set,
// closing the handle causes Windows to terminate all still-running child processes in the job.
func (j *JobObject) Close() error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.handle == 0 {
		return nil
	}
	j.closed = true
	h := j.handle
	j.handle = 0
	return windows.CloseHandle(h)
}
