package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
)

// Event names carried as both the slog message and the legacy "event"
// attribute, so journal queries written against the old JSON lines keep
// matching.
const (
	eventRequest        = "amg_request"
	eventReviewBaseline = "amg_review_baseline"
	eventOAuth          = "amg_oauth"
	// eventFileImport is the audit record for file_transfer(action=import):
	// the source host only, never the signed URL or its query.
	eventFileImport = "amg_file_import"
)

// newRequestLogger returns the process logger: one JSON object per line, in
// the same shape on stderr (collected by journald) as in tests.
func newRequestLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{ReplaceAttr: redactSensitiveAttr}))
}

// logEvent is the single exit for structured diagnostics. Every event carries
// its name as the message and as the "event" attribute. Callers pass only
// server-owned labels; see the note on requestTrace.emit. A nil logger keeps
// tests and embedded use quiet.
func logEvent(logger *slog.Logger, level slog.Level, event string, attrs ...slog.Attr) {
	if logger == nil {
		return
	}
	all := make([]slog.Attr, 0, len(attrs)+1)
	all = append(all, slog.String("event", event))
	all = append(all, attrs...)
	logger.LogAttrs(context.Background(), level, event, all...)
}

// sensitiveKeyParts is a last-resort denylist on attribute names. No event
// emits such a key today; it only stops a future careless attribute from
// printing a secret.
var sensitiveKeyParts = []string{"token", "secret", "authorization", "password", "credential", "cookie"}

func redactSensitiveAttr(_ []string, a slog.Attr) slog.Attr {
	if a.Value.Kind() == slog.KindGroup {
		return a
	}
	key := strings.ToLower(a.Key)
	for _, part := range sensitiveKeyParts {
		if strings.Contains(key, part) {
			return slog.String(a.Key, "[redacted]")
		}
	}
	return a
}

// sdkLogger is the logger handed to the MCP SDK. It shares the process
// handler but passes only WARN and above: at INFO the SDK writes several
// session lifecycle lines (including the Mcp-Session-Id) for every request,
// and the sessionless endpoint creates a session per request. Records carry
// component=mcp-sdk to separate them from this server's own events.
func sdkLogger(base *slog.Logger) *slog.Logger {
	if base == nil {
		return nil
	}
	return slog.New(minLevelHandler{Handler: base.Handler(), min: slog.LevelWarn}).With("component", "mcp-sdk")
}

type minLevelHandler struct {
	slog.Handler
	min slog.Level
}

func (h minLevelHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.min && h.Handler.Enabled(ctx, level)
}

func (h minLevelHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return minLevelHandler{Handler: h.Handler.WithAttrs(attrs), min: h.min}
}

func (h minLevelHandler) WithGroup(name string) slog.Handler {
	return minLevelHandler{Handler: h.Handler.WithGroup(name), min: h.min}
}

// exitProcess is os.Exit; a test replaces it to observe fatal.
var exitProcess = os.Exit

// fatal logs at ERROR and exits with status 1, the contract log.Fatal had.
func fatal(logger *slog.Logger, msg string, err error) {
	if err != nil {
		logger.Error(msg, "error", err)
	} else {
		logger.Error(msg)
	}
	exitProcess(1)
}
