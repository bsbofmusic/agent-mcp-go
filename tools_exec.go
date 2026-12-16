package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

type RunCommandInput struct {
	Command         string   `json:"command"`
	Args            []string `json:"args,omitempty"`
	Timeout         int      `json:"timeout,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	Workdir         string   `json:"workdir,omitempty" jsonschema:"Optional working directory; defaults to default_workdir."`
}

func (a *App) runArgvCommand(ctx context.Context, in RunCommandInput) (CommandOutput, bool, error) {
	c := a.config.Get()
	if in.Command == "" || in.Command == "." || in.Command == ".." || strings.ContainsAny(in.Command, "/\\ \t\r\n") {
		return CommandOutput{}, false, errors.New("binary must be a single executable name")
	}
	if in.Timeout < 0 {
		return CommandOutput{}, false, errors.New("timeout must be nonnegative")
	}
	if in.MaxOutputTokens < 0 {
		return CommandOutput{}, false, errors.New("max_output_tokens must be nonnegative")
	}
	if int64(in.Timeout) > int64(c.CommandTimeoutSec)*1000 {
		return CommandOutput{}, false, errors.New("timeout exceeds config maximum")
	}
	timeout := time.Duration(in.Timeout) * time.Millisecond
	if in.Timeout == 0 {
		timeout = time.Duration(c.CommandTimeoutSec) * time.Second
	}
	childCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	binary, err := executionBinary(c, in.Command)
	if err != nil {
		return CommandOutput{}, false, err
	}
	workdir, err := resolveConfigPath(c, in.Workdir)
	if err != nil {
		return CommandOutput{}, false, err
	}
	info, err := os.Stat(workdir)
	if err != nil {
		return CommandOutput{}, false, err
	}
	if !info.IsDir() {
		return CommandOutput{}, false, fmt.Errorf("workdir is not a directory: %s", workdir)
	}
	if err := verifyDirWithinRoot(c.WorkRoot, workdir); err != nil {
		return CommandOutput{}, false, err
	}
	cmd := executionCommand(childCtx, binary, in.Args...)
	cmd.Dir = workdir
	cmd.Env = executionEnvironment(c)
	b := newShellBuffer(c.MaxOutputBytes, in.MaxOutputTokens)
	cmd.Stdout = b
	cmd.Stderr = b
	started := time.Now()
	err = runExecution(cmd)
	if err != nil && cmd.ProcessState == nil && childCtx.Err() == nil {
		return CommandOutput{}, true, err
	}
	output, truncated := b.Snapshot()
	if truncated {
		output += "\n[truncated]"
	}
	exitCode := -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	output += fmt.Sprintf("\n\nexit code: %d", exitCode)
	errMsg := ""
	if childCtx.Err() != nil {
		errMsg = childCtx.Err().Error()
		output += fmt.Sprintf("\ncontext=%v", childCtx.Err())
	}
	return CommandOutput{
		Output:             output,
		Finished:           true,
		ExitCode:           exitCode,
		Truncated:          truncated,
		Error:              errMsg,
		OriginalTokenCount: (len(output) + 3) / 4,
		WallTimeSeconds:    time.Since(started).Seconds(),
	}, err != nil, nil
}
