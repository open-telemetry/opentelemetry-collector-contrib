// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package commander

import (
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Go runtime can swallow a Ctrl-Break that arrives while it is still bootstrapping, leaving the agent running.
const minAgentAgeForShutdownSignal = 500 * time.Millisecond

var (
	kernel32API = windows.NewLazySystemDLL("kernel32.dll")

	ctrlEventProc = kernel32API.NewProc("GenerateConsoleCtrlEvent")
)

func sendShutdownSignal(process *os.Process) error {
	// signaling with os.Interrupt is not supported on windows systems,
	// so we need to use the windows API to properly send a graceful shutdown signal.
	// See: https://learn.microsoft.com/en-us/windows/console/generateconsolectrlevent
	r, _, e := ctrlEventProc.Call(syscall.CTRL_BREAK_EVENT, uintptr(process.Pid))
	if r == 0 {
		return fmt.Errorf("sendShutdownSignal to PID '%d': %w", process.Pid, e)
	}

	return nil
}

func sysProcAttrs() *syscall.SysProcAttr {
	// By default, a ctrl-break event applies to a whole process group, which ends up
	// shutting down the supervisor. Instead, we spawn the collector in its own process
	// group, so that sending a ctrl-break event shuts down just the collector.
	return &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
}

var (
	jobOnce sync.Once
	jobH    windows.Handle
	jobErr  error
)

// supervisorJob returns a job object configured so that closing its last handle
// terminates every process still assigned to it. One job is created per
// Supervisor process and reused for every agent process it starts, including
// restarts.
//
// The handle is deliberately never closed. Closing it is what terminates the
// members, so we rely on the OS closing it when the Supervisor process itself
// goes away - including on a crash or a forced kill, where Commander.Stop never
// gets to run.
func supervisorJob() (windows.Handle, error) {
	jobOnce.Do(func() {
		// A nil jobAttr requests the default security descriptor and, more
		// importantly, a non-inheritable handle: a handle inherited by the agent
		// would keep the job alive after the Supervisor died, which would defeat
		// the whole mechanism.
		h, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			jobErr = fmt.Errorf("CreateJobObject: %w", err)
			return
		}

		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
			BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
				LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
			},
		}
		if _, err = windows.SetInformationJobObject(
			h,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
		); err != nil {
			_ = windows.CloseHandle(h)
			jobErr = fmt.Errorf("SetInformationJobObject: %w", err)
			return
		}

		jobH = h
	})

	return jobH, jobErr
}

// superviseLifetime assigns the agent process to the Supervisor's job object so
// that Windows terminates the agent if the Supervisor exits without stopping it.
// Process groups and job objects are independent, so the graceful shutdown path
// is unaffected.
func superviseLifetime(process *os.Process) error {
	job, err := supervisorJob()
	if err != nil {
		return err
	}

	// WithHandle keeps the process handle valid for the duration of the
	// callback, so the assignment cannot land on a reused PID.
	var assignErr error
	if err := process.WithHandle(func(handle uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(handle))
	}); err != nil {
		return fmt.Errorf("process handle unavailable: %w", err)
	}
	if assignErr != nil {
		return fmt.Errorf("AssignProcessToJobObject: %w", assignErr)
	}

	return nil
}

// openAgentLogFile opens the file that captures the managed agent's
// stdout/stderr. Unlike Unix, Go's os.O_APPEND does not survive handle
// inheritance on Windows: the agent child inherits the raw handle and writes at
// its own file offset, so after an external copytruncate-style rotation
// truncates the file, the child's next write recreates the old size as a
// zero-filled hole. Opening with a pure FILE_APPEND_DATA handle (no
// FILE_WRITE_DATA) instead makes the kernel force every write through the
// handle - including the inherited child's - to the current end-of-file, so
// rotation actually reclaims space.
func openAgentLogFile(path string) (*os.File, error) {
	// A FILE_APPEND_DATA-only handle cannot truncate on open, so truncate first
	// through a throwaway write-only handle to match O_TRUNC on Unix.
	trunc, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	if err = trunc.Close(); err != nil {
		return nil, fmt.Errorf("closing truncation handle for %s: %w", path, err)
	}

	pathp, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(
		pathp,
		windows.FILE_APPEND_DATA,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}
