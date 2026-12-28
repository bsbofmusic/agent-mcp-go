package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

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
	if strings.ContainsAny(name, `/\`) {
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

type execution struct {
	*exec.Cmd
}

func executionCommand(ctx context.Context, name string, args ...string) *execution {
	cmd := &execution{Cmd: exec.CommandContext(ctx, name, args...)}
	// Bound os/exec's wait for output pipe holders after cancellation or exit.
	cmd.WaitDelay = executionWaitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = cmd.killGroup
	return cmd
}

func runExecution(cmd *execution) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Wait()
}
