# Contributing to AMG

AMG follows a strict single-binary, zero-bloat philosophy: lean on Go's standard library, the official `modelcontextprotocol/go-sdk`, and native host tools (`git`, `rg`) rather than adding heavy dependencies.

## Before Opening a PR

1. Read `AGENTS.md` if present, and keep changes focused and minimal.
2. Run formatting, vet, and the full test suite locally on Linux. [CI](.github/workflows/ci.yml) runs the suite natively on both `amd64` and `arm64`.

```sh
gofmt -w *.go
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
```

3. Do not add new third-party modules to `go.mod` without a clear justification.
