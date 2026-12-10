package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestTier2WindowsExecutionShellStdin(t *testing.T) {
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	manager := NewSessionManager()
	t.Cleanup(func() { _ = manager.shutdown() })
	// The quotes at the beginning of the script and the chained command
	// exercise cmd.exe's own parsing, which differs from the Windows argv ABI.
	s, err := manager.start(Config{WorkRoot: dir, CommandTimeoutSec: 20, MaxOutputBytes: 4096}, CommandInput{
		Shell: "cmd.exe",
		Cmd:   `"` + executable + `" "-test.run=^TestWindowsExecutionFixture$" -- stdin && echo NATIVE_SHELL`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out := s.snapshot(); out.Finished {
		t.Fatalf("shell exited before stdin: %+v", out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	large := strings.Repeat("x", 2<<20)
	begin := time.Now()
	if n, err := s.writeContext(ctx, large); !errors.Is(err, context.DeadlineExceeded) || n >= len(large) {
		t.Fatalf("backpressured stdin did not obey deadline: %d, %v", n, err)
	}
	if elapsed := time.Since(begin); elapsed > 2*time.Second {
		t.Fatalf("backpressured stdin took %s to observe cancellation", elapsed)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	nextCtx, nextCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer nextCancel()
	if n, err := s.writeContext(nextCtx, "NEXT"); n != 4 || err != nil {
		t.Fatalf("write after deadline: %d, %v", n, err)
	}
	_ = s.stdin.Close()
	if out := s.wait(3000); !out.Finished || out.ExitCode != 0 || !strings.Contains(out.Output, "NATIVE_SHELL") {
		t.Fatalf("shell did not receive EOF and finish the command: %+v", out)
	}
	got, err := os.ReadFile(filepath.Join(dir, "received"))
	if err != nil || !bytes.HasSuffix(got, []byte("NEXT")) || bytes.Count(got, []byte("NEXT")) != 1 || len(got) >= len(large)+4 {
		t.Fatalf("received input was replayed or incomplete: length=%d, err=%v", len(got), err)
	}
}

func TestTier2WindowsExecutionArgvAndJob(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	args := []string{"space in arg", `quote"inside`, `trailing\`, "", "x&echo y"}
	cmd := executionCommand(context.Background(), executable, append([]string{"-test.run=^TestWindowsExecutionFixture$", "--", "argv"}, args...)...)
	cmd.Stdout = &stdout
	if err := runExecution(cmd); err != nil {
		t.Fatalf("argv: %v", err)
	}
	want, _ := json.Marshal(args)
	if !bytes.Equal(bytes.TrimSpace(stdout.Bytes()), want) {
		t.Fatalf("argv: got %q, want %q", stdout.Bytes(), want)
	}
	for _, mode := range []string{"parent-exit", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			parent := executionCommand(ctx, executable, "-test.run=^TestWindowsExecutionFixture$", "--", mode)
			parent.Dir = dir
			pipe, err := parent.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := parent.Start(); err != nil {
				t.Fatal(err)
			}
			// Hold this actual descendant's handle before allowing its parent
			// to exit or be canceled. The descendant inherits the output pipe.
			descendant, err := waitForWindowsFixtureChild(ctx, dir)
			if err != nil {
				cancel()
				_ = parent.Wait()
				t.Fatal(err)
			}
			defer windows.CloseHandle(descendant)
			defer windows.TerminateProcess(descendant, 1)
			if mode == "cancel" {
				cancel()
			} else if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			wait, err := windows.WaitForSingleObject(descendant, 3000)
			if err != nil || wait != windows.WAIT_OBJECT_0 {
				_ = windows.TerminateProcess(descendant, 1)
				t.Errorf("descendant survived %s: wait=%d, err=%v", mode, wait, err)
			}
			_, _ = io.Copy(io.Discard, pipe)
			if err := parent.Wait(); (err == nil) != (mode == "parent-exit") || parent.ProcessState == nil {
				t.Fatalf("parent not reaped as expected: state=%v, err=%v", parent.ProcessState, err)
			}
		})
	}
}

func waitForWindowsFixtureChild(ctx context.Context, dir string) (windows.Handle, error) {
	for ctx.Err() == nil {
		data, err := os.ReadFile(filepath.Join(dir, "pid"))
		if err == nil {
			pid, err := strconv.ParseUint(string(data), 10, 32)
			if err == nil {
				return windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return 0, ctx.Err()
}

func TestWindowsExecutionFixture(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" {
		return
	}
	switch os.Args[3] {
	case "argv":
		_ = json.NewEncoder(os.Stdout).Encode(os.Args[4:])
	case "descendant":
		time.Sleep(15 * time.Second)
	case "parent-exit", "cancel":
		child := exec.Command(os.Args[0], "-test.run=^TestWindowsExecutionFixture$", "--", "descendant")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile("pid", []byte(strconv.Itoa(child.Process.Pid)), 0600); err != nil {
			os.Exit(2)
		}
		windowsExecutionFixtureWait()
	case "stdin":
		windowsExecutionFixtureWait()
		data, err := io.ReadAll(os.Stdin)
		if err != nil || os.WriteFile("received", data, 0600) != nil {
			os.Exit(3)
		}
	default:
		return
	}
	os.Exit(0)
}

func windowsExecutionFixtureWait() {
	for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); {
		if _, err := os.Stat("release"); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	os.Exit(4)
}
