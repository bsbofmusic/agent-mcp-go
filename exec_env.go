package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Match a POSIX Bash execution environment when the platform has one;
// retain /bin/sh as the portable fallback.
func defaultExecShell() string {
	if bash, err := exec.LookPath("bash"); err == nil {
		return bash
	}
	return "/bin/sh"
}

// executionPath extends a service manager's minimal PATH with configured and
// standard user executable directories, preserving the operator's precedence.
// It is shared by process creation and the model-facing environment report.
func executionPath(c Config) string {
	parts := filepath.SplitList(os.Getenv("PATH"))
	parts = append(parts, c.ExecutableDirs...)
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		parts = append(parts, filepath.Join(home, ".local", "bin"), filepath.Join(home, ".nix-profile", "bin"))
	}
	var unique []string
	seen := map[string]bool{}
	for _, part := range parts {
		// Never implicitly add the current working directory to command lookup.
		if !filepath.IsAbs(part) {
			continue
		}
		part = filepath.Clean(part)
		if !seen[part] {
			unique = append(unique, part)
			seen[part] = true
		}
	}
	return strings.Join(unique, string(os.PathListSeparator))
}

func executionEnvironment(c Config) []string {
	return append(os.Environ(), "PATH="+executionPath(c))
}

func executionBinary(c Config, name string) (string, error) {
	if strings.ContainsAny(name, `/\\`) {
		return exec.LookPath(name)
	}
	for _, dir := range filepath.SplitList(executionPath(c)) {
		if path, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return path, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

const executionWaitDelay = 250 * time.Millisecond
const executionShutdownTimeout = 2 * time.Second

// Commands own a process group so cancellation also reaches descendants that
// inherited an output pipe. WaitDelay bounds pipe copying after parent exit.
func executionCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = executionWaitDelay
	if runtime.GOOS == "linux" {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return killExecutionGroup(cmd) }
	}
	return cmd
}

func killExecutionGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	if runtime.GOOS != "linux" {
		return cmd.Process.Kill()
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

func waitExecution(cmd *exec.Cmd) error {
	err := cmd.Wait()
	// Parent exit does not prove its descendants exited. This also cleans up
	// inherited-pipe holders after WaitDelay has closed the parent's pipe ends.
	_ = killExecutionGroup(cmd)
	return err
}

func runExecution(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	return waitExecution(cmd)
}
