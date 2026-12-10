package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const executionShellLanguage = "Windows cmd.exe"
const executionETXDescription = "Bytes for stdin; a lone ETX terminates the Windows process tree."
const executionShellOverrideDescription = "Windows shell override for action=exec; accepts cmd or cmd.exe."

func defaultExecShell() string {
	if dir, err := windows.GetSystemDirectory(); err == nil {
		return filepath.Join(dir, "cmd.exe")
	}
	return "cmd.exe"
}

func shellExecutionCommand(ctx context.Context, shell, script string) (*execution, error) {
	if shell != "" && !strings.EqualFold(shell, "cmd") && !strings.EqualFold(shell, "cmd.exe") {
		return nil, errors.New("only cmd.exe is allowed on Windows")
	}
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, fmt.Errorf("resolve Windows system directory: %w", err)
	}
	shell = filepath.Join(dir, "cmd.exe")
	cmd := executionCommand(ctx, shell, "/D", "/S", "/C", script)
	// cmd.exe does not use the Windows argv quoting convention. /S removes
	// one outer pair of quotes, leaving the caller's command text intact.
	cmd.SysProcAttr.CmdLine = syscall.EscapeArg(shell) + ` /D /S /C "` + script + `"`
	return cmd, nil
}

func (cmd *execution) sessionStdinPipe() (*os.File, error) {
	id, err := randomID()
	if err != nil {
		return nil, err
	}
	name := `\\.\pipe\agent-mcp-go-stdin-` + id
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("resolve shell stdin pipe owner: %w", err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return nil, fmt.Errorf("restrict shell stdin pipe access: %w", err)
	}
	security := windows.SecurityAttributes{SecurityDescriptor: descriptor}
	security.Length = uint32(unsafe.Sizeof(security))
	// Keep the child side synchronous for native stdin, and open the parent's
	// writer as a connected overlapped client handle with FILE_READ_ATTRIBUTES
	// so Go's os.NewFile detects non-blocking mode and registers it with IOCP.
	const readerFlags = windows.PIPE_ACCESS_INBOUND | windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	readHandle, err := windows.CreateNamedPipe(path, readerFlags, windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 0, 16<<10, 0, &security)
	if err != nil {
		return nil, fmt.Errorf("create shell stdin pipe: %w", err)
	}
	writeHandle, err := windows.CreateFile(path, windows.GENERIC_WRITE|windows.FILE_READ_ATTRIBUTES, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		_ = windows.CloseHandle(readHandle)
		return nil, fmt.Errorf("open shell stdin pipe: %w", err)
	}
	stdin := os.NewFile(uintptr(writeHandle), name)
	if err := stdin.SetWriteDeadline(time.Time{}); err != nil {
		_ = stdin.Close()
		_ = windows.CloseHandle(readHandle)
		return nil, fmt.Errorf("shell stdin does not support write deadlines: %w", err)
	}
	// A successfully opened client has already connected. The single
	// instance prevents any other process from joining this connection.
	cmd.stdinReader = os.NewFile(uintptr(readHandle), name)
	cmd.Stdin = cmd.stdinReader
	return stdin, nil
}
