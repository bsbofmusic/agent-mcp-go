package main

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxEmbeddedResourceBytes = 32 * 1024 * 1024

// Exported resource identities are random capabilities, not enumerable files.
// Large payloads remain on the signed HTTP transfer path to bound MCP memory.
func (a *App) registerExportResources(server *mcp.Server) {
	// All sessions on both HTTP endpoints share this server. Bound concurrent
	// snapshot reads before opening files, including while tickets are queued.
	slots := make(chan struct{}, 4)
	server.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "agentmcp://artifact/{id}",
		Name:        "Exported immutable file snapshot",
		Description: "Read an immutable exported file snapshot (up to 32 MiB); use its HTTPS transfer URL for larger files.",
	}, func(ctx context.Context, request *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return a.readExportResource(ctx, request.Params.URI, slots)
	})
}

func (a *App) readExportResource(ctx context.Context, raw string, slots chan struct{}) (*mcp.ReadResourceResult, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "agentmcp" || parsed.Host != "artifact" {
		return nil, mcp.ResourceNotFoundError(raw)
	}
	id := strings.TrimPrefix(parsed.Path, "/")
	if len(id) != 40 || strings.Contains(id, "/") {
		return nil, mcp.ResourceNotFoundError(raw)
	}
	expectedDir := filepath.Join(a.config.Get().StateDir, "exports")
	isExport := func(item ticket) bool {
		return item.direction == "download" && item.tempPath != "" && filepath.Dir(item.path) == expectedDir
	}
	if item, ok := a.transfers.get(id); !ok || !isExport(item) {
		return nil, mcp.ResourceNotFoundError(raw)
	}
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, ticket, e := a.transfers.openDownload(id)
	if e != nil {
		return nil, mcp.ResourceNotFoundError(raw)
	}
	defer f.Close()
	if !isExport(ticket) {
		return nil, mcp.ResourceNotFoundError(raw)
	}
	b, e := readResourceBlob(f)
	if e != nil {
		return nil, e
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
		URI: raw, MIMEType: ticket.mimeType, Blob: b,
	}}}, nil
}

func readResourceBlob(f *os.File) ([]byte, error) {
	fi, e := f.Stat()
	if e != nil {
		return nil, e
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("MCP resource must be a regular file")
	}
	if fi.Size() > maxEmbeddedResourceBytes {
		return nil, errors.New("resource too large for MCP; use its signed HTTPS URL")
	}
	b, e := io.ReadAll(io.LimitReader(f, maxEmbeddedResourceBytes+1))
	if e != nil {
		return nil, e
	}
	if len(b) > maxEmbeddedResourceBytes {
		return nil, errors.New("MCP resource size exceeded")
	}
	return b, nil
}
