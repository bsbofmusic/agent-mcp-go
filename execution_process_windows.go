package main

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type executionPlatform struct {
	jobMu       sync.Mutex // serializes attach, cancellation and close
	job         windows.Handle
	jobDone     chan struct{}
	stdinReader *os.File
}

func (cmd *execution) configurePlatform() {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	cmd.Cancel = cmd.terminateJob
}

func (cmd *execution) terminateJob() error {
	cmd.jobMu.Lock()
	defer cmd.jobMu.Unlock()
	if cmd.job == 0 {
		return os.ErrProcessDone
	}
	return windows.TerminateJobObject(cmd.job, 1)
}

func (cmd *execution) closeJob() {
	cmd.jobMu.Lock()
	defer cmd.jobMu.Unlock()
	if cmd.job != 0 {
		_ = windows.CloseHandle(cmd.job)
		cmd.job = 0
	}
}

func (cmd *execution) Start() error {
	if cmd.Process != nil {
		return errors.New("exec: already started")
	}
	if cmd.stdinReader != nil {
		defer cmd.stdinReader.Close()
	}
	if err := cmd.startInJob(); err != nil {
		cmd.closeJob()
		if cmd.Process != nil {
			// Assignment may have failed, leaving the suspended process
			// outside the job. Kill and reap that exact process handle.
			_ = cmd.Process.Kill()
			_ = cmd.Cmd.Wait()
		}
		return err
	}
	return nil
}

func (cmd *execution) startInJob() error {
	cmd.jobMu.Lock()
	defer cmd.jobMu.Unlock()
	if err := cmd.Cmd.Start(); err != nil {
		return err
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create command job: %w", err)
	}
	cmd.job = job
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return fmt.Errorf("configure command job: %w", err)
	}
	var watchHandle windows.Handle
	var attachErr error
	if err := cmd.Process.WithHandle(func(handle uintptr) {
		process := windows.Handle(handle)
		if err := windows.AssignProcessToJobObject(job, process); err != nil {
			attachErr = fmt.Errorf("attach command to job: %w", err)
			return
		}
		// Own a separate reference so that os/exec can reap the process
		// concurrently without invalidating the normal-exit observer.
		self := windows.CurrentProcess()
		if err := windows.DuplicateHandle(self, process, self, &watchHandle, windows.SYNCHRONIZE, false, 0); err != nil {
			attachErr = fmt.Errorf("duplicate command process handle: %w", err)
		}
	}); err != nil {
		return err
	}
	if attachErr != nil {
		return attachErr
	}
	if err := resumePrimaryThread(uint32(cmd.Process.Pid)); err != nil {
		_ = windows.CloseHandle(watchHandle)
		return fmt.Errorf("resume command primary thread: %w", err)
	}
	cmd.jobDone = make(chan struct{})
	go func() {
		defer close(cmd.jobDone)
		defer windows.CloseHandle(watchHandle)
		// Close the last job handle at parent exit. Descendants holding an
		// output pipe must die even when the caller reads it before Wait.
		_, _ = windows.WaitForSingleObject(watchHandle, windows.INFINITE)
		cmd.closeJob()
	}()
	return nil
}

var getProcessIDOfThread = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessIdOfThread")

// os/exec closes the original thread handle. Toolhelp can recover the only
// thread of a CREATE_SUSPENDED process before any of its own code runs. The
// process object stays referenced throughout, keeping its PID from reuse.
func resumePrimaryThread(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{}
	for first := true; ; first = false {
		entry.Size = uint32(unsafe.Sizeof(entry))
		if first {
			err = windows.Thread32First(snapshot, &entry)
		} else {
			err = windows.Thread32Next(snapshot, &entry)
		}
		if err != nil {
			return err
		}
		if entry.OwnerProcessID == pid {
			break
		}
	}
	thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME|windows.THREAD_QUERY_LIMITED_INFORMATION, false, entry.ThreadID)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(thread)
	// An external termination could free the TID between the snapshot and
	// OpenThread. Validate ownership before resuming the opened thread.
	owner, _, err := getProcessIDOfThread.Call(uintptr(thread))
	if owner == 0 {
		return err
	}
	if owner != uintptr(pid) {
		return errors.New("primary thread no longer belongs to command")
	}
	count, err := windows.ResumeThread(thread)
	if err == nil && count != 1 {
		return fmt.Errorf("unexpected primary thread suspend count %d", count)
	}
	return err
}

func (cmd *execution) Wait() error {
	err := cmd.Cmd.Wait()
	if cmd.jobDone != nil {
		<-cmd.jobDone
	}
	return err
}
