# Contributing to AMG

AMG follows a strict single-binary, zero-bloat philosophy: lean on Go's standard library, the official `modelcontextprotocol/go-sdk`, and native host tools (`git`, `rg`) rather than adding heavy dependencies.

## Before Opening a PR

1. Read `AGENTS.md` if present, and keep changes focused and minimal.
2. Run formatting, vet, and the full test suite locally:

```sh
gofmt -w *.go
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
```

3. Verify cross-platform compilation when touching OS-specific files (`*_posix.go`, `*_windows.go`, `*_linux.go`, `*_darwin.go`, `search_portable.go`).
4. Do not add new third-party modules to `go.mod` without a clear justification.
