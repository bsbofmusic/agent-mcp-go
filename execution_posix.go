//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

const executionShellLanguage = "POSIX shell"
const executionETXDescription = "Bytes for stdin; a lone ETX terminates (SIGKILL) the process group."
const executionShellOverrideDescription = "Shell binary override for action=exec."

func defaultExecShell() string {
	if bash, err := exec.LookPath("bash"); err == nil {
		return bash
	}
	return "/bin/sh"
}

func shellExecutionCommand(ctx context.Context, shell, script string) (*execution, error) {
	switch shell {
	case "":
		shell = defaultExecShell()
	case "sh", "/bin/sh":
		shell = "/bin/sh"
	case "bash", "/bin/bash":
		var err error
		shell, err = exec.LookPath("bash")
		if err != nil {
			return nil, errors.New("bash is not installed")
		}
	default:
		return nil, errors.New("only sh or bash is allowed")
	}
	return executionCommand(ctx, shell, "-c", script), nil
}

func (cmd *execution) sessionStdinPipe() (*os.File, error) {
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Refuse a non-pollable replacement rather than leaving a stalled writer.
	stdin, ok := pipe.(*os.File)
	if !ok {
		err = errors.New("shell stdin is not an OS pipe")
	} else if err = stdin.SetWriteDeadline(time.Time{}); err != nil {
		err = fmt.Errorf("shell stdin does not support write deadlines: %w", err)
	}
	if err != nil {
		_ = pipe.Close()
		if reader, ok := cmd.Stdin.(io.Closer); ok {
			_ = reader.Close()
		}
		return nil, err
	}
	return stdin, nil
}
