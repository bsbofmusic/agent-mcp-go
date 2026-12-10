//go:build linux || darwin

package main

import (
	"errors"
	"os"
	"syscall"
)

type executionPlatform struct{}

func (cmd *execution) configurePlatform() {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = cmd.killGroup
}

func (cmd *execution) killGroup() error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

func (cmd *execution) Wait() error {
	err := cmd.Cmd.Wait()
	// A successful parent exit can still leave process-group members behind.
	if cmd.ProcessState != nil {
		_ = cmd.killGroup()
	}
	return err
}
