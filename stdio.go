package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func runStdio(ctx context.Context, workRoot string, logOutput io.Writer) (err error) {
	// A disconnect may close stderr as well. Go normally exits on SIGPIPE
	// from a standard descriptor, which would bypass command cleanup.
	pipeSignals := make(chan os.Signal, 1)
	signal.Notify(pipeSignals, syscall.SIGPIPE)
	defer signal.Stop(pipeSignals)
	logger, flush := newStdioLogger(logOutput)
	defer func() {
		if err != nil {
			logEvent(logger, slog.LevelError, "stdio server failed", slog.Any("error", err))
		}
		flush()
	}()
	slog.SetDefault(logger)
	root, err := existingWorkspace(workRoot)
	if err != nil {
		return err
	}
	app := newWorkspaceApp(&ConfigStore{cfg: Config{WorkRoot: root}})
	app.requestLogger = logger
	app.reportSearchAvailability()
	return errors.Join(serveStdio(ctx, app.mcpServer(false), os.Stdin, os.Stdout), app.sessions.shutdown())
}

type stdioLogQueue chan []byte

func (q stdioLogQueue) Write(p []byte) (int, error) {
	if len(q) < cap(q) {
		select {
		case q <- bytes.Clone(p):
		default:
		}
	}
	return len(p), nil
}

// A client may abandon stderr while the MCP connection is still open. Keep
// logs off the request path, dropping them when the bounded queue fills.
func newStdioLogger(dst io.Writer) (*slog.Logger, func()) {
	queue := make(stdioLogQueue, 64)
	closing, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case record := <-queue:
				if _, err := dst.Write(record); err != nil {
					return
				}
			case <-closing:
				for range len(queue) {
					if _, err := dst.Write(<-queue); err != nil {
						return
					}
				}
				return
			}
		}
	}()
	return newRequestLogger(queue), func() {
		close(closing)
		timer := time.NewTimer(100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}
}

func serveStdio(ctx context.Context, server *mcp.Server, stdin io.Reader, stdout io.Writer) error {
	// Close the relay pipes on disconnect to unblock SDK writes even when
	// the client has stopped reading stdout.
	protocolIn, input, err := os.Pipe()
	if err != nil {
		return err
	}
	defer protocolIn.Close()
	defer input.Close()
	output, protocolOut, err := os.Pipe()
	if err != nil {
		return err
	}
	defer output.Close()
	defer protocolOut.Close()

	parentCtx := ctx
	ctx, disconnect := context.WithCancelCause(parentCtx)
	defer disconnect(nil)
	defer context.AfterFunc(ctx, func() {
		_ = input.Close()
		_ = output.Close()
	})()
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(reqCtx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			reqCtx, cancel := context.WithCancel(reqCtx)
			defer cancel()
			defer context.AfterFunc(ctx, cancel)()
			return next(reqCtx, method, req)
		}
	})
	session, err := server.Connect(ctx, &mcp.IOTransport{Reader: protocolIn, Writer: protocolOut}, nil)
	if err != nil {
		return err
	}
	go func() {
		err := relayStdio(input, stdin)
		if err == nil {
			err = io.EOF // io.Copy reports a clean input EOF as nil.
		}
		disconnect(err)
	}()
	go func() {
		// IOTransport closes its writer on protocol errors. A clean EOF here
		// must not mask the error returned by Wait as a client disconnect.
		if err := relayStdio(stdout, output); err != nil {
			disconnect(err)
		}
	}()
	err = session.Wait()
	cause := context.Cause(ctx)
	if parentCtx.Err() != nil || errors.Is(cause, io.EOF) {
		return nil
	}
	if cause != nil {
		return cause
	}
	return err
}

func relayStdio(dst io.Writer, src io.Reader) error {
	// Keep reads and writes separate. A blocking write to an inherited pipe
	// must not hold the SDK pipe's file descriptor open via splice.
	_, err := io.Copy(struct{ io.Writer }{dst}, struct{ io.Reader }{src})
	return err
}
