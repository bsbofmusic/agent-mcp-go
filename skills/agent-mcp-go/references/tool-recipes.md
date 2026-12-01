# AMG tool recipes

Supporting detail for [`SKILL.md`](../SKILL.md). Parameter sets below are the shape the merged tools
currently accept; confirm against the live `tools/list` schema and `brief {"sections":"config"}` for
the running version and current limits before relying on any value.

## Discovery prelude

Every non-trivial session starts with three cheap reads, not a guess:

```json
{"sections": "config"}
```
```json
{"action": "list", "compact": true, "limit": 20}
```
```json
// host-provided: tools/list
```

`config` gives live values next to their defaults and ranges, so it is also how you tell whether a
default has been tuned on this deployment.

## `shell` — session lifecycle

The pattern for a long-running command:

1. Start it, tolerating an early return:
   ```json
   {"action": "exec", "cmd": "npm run build", "workdir": "/srv/web", "yield_time_ms": 8000}
   ```
2. If the result carries a `session_id`, poll rather than restart:
   ```json
   {"action": "stdin", "session_id": 4821, "chars": "", "yield_time_ms": 5000}
   ```
3. Send input when the process is waiting on stdin:
   ```json
   {"action": "stdin", "session_id": 4821, "chars": "yes\n"}
   ```
4. Interrupt or terminate:
   ```json
   {"action": "stdin", "session_id": 4821, "chars": "\u0003"}
   {"action": "stop",  "session_id": 4821}
   ```

Notes that matter in practice:

- A `session_id` belongs to the MCP session. A stateless client that reconnects may not be able to
  resume the same handle; prefer short `yield_time_ms` cycles over assuming continuation.
- `timeout_seconds` bounds the whole command, not one poll. It is capped by configuration.
- `max_output_tokens` bounds the returned text only; it does not stop the process writing.
- `mode=argv` (or `action=argv`) takes `command` plus `args` and performs no shell expansion. Use it
  whenever an argument contains `$`, `*`, spaces or quotes.
- `shell` (the binary override) applies to `exec` only.

## `edit_file` — patch discipline

Preflight, then apply:

```json
{"mode": "patch", "dry_run": true, "patch": "*** Begin Patch\n*** Update File: pkg/app.go\n@@ func Run() error {\n-\treturn nil\n+\treturn runAll()\n*** End Patch\n"}
```
```json
{"mode": "patch", "patch": "*** Begin Patch\n*** Update File: pkg/app.go\n@@ …\n*** End Patch\n"}
```

- `mode=write` is a full replacement: read the current file first, then send the whole new body. It
  is not a merge and it will drop anything you did not include.
- `dry_run` on `mode=write` is an error, not a no-op.
- `"content": ""` on `mode=write` writes an empty file (or truncates one); an omitted `content` is an
  error.
- A patch that fails preflight changes nothing; rollback is best-effort for the applied case.
- Two agents patching the same file need separate worktrees, not separate `dry_run`s.

## `find` + `search` — bounded inspection

```json
{"mode": "tree", "path": "/srv/app", "depth": 2}
```
```json
{"mode": "glob", "pattern": "**/*_test.go", "path": "/srv/app"}
```
```json
{"pattern": "TODO\\(|FIXME", "path": "/srv/app", "include": "*.go", "context": 1, "max_results": 200}
```
```json
{"pattern": "deprecated", "path": "/srv/app", "files_only": true}
```

Both run on ripgrep, skip `.gitignore` paths and generated/vendor directories, and `search` skips binary
files (a NUL byte, not a file extension). An invalid glob such as `[` or an invalid regex is an error,
not "no matches". If a
result looks truncated, narrow the pattern or path rather than raising `max_results` first — the
entry ceiling is a runtime setting and raising it has a cost on large trees.

## `show_changes` — review bookkeeping

```json
{"directory": "/srv/app", "since": "project_open", "include_patch": true}
```
```json
{"directory": "/srv/app", "since": "last_review", "advance": true, "scope": "app-review-2026-11"}
```

- `since` accepts only `project_open` and `last_review`; anything else is rejected.
- The summary lists every changed path with its status, with or without `include_patch`.
- `project_open` diffs against the tree captured when the project baseline was taken.
- `last_review` diffs against the stored checkpoint for that scope.
- `advance=true` stores the current tree as the new checkpoint **after** the review succeeds.
- Without a scope there is no checkpoint file: the call still returns a project-baseline diff and
  says so. `advance=true` in that situation errors instead of silently pretending.

## `skills` — catalogue reads

```json
{"action": "list", "search": "release", "limit": 10}
```
```json
{"action": "read", "name": "some-owner", "offset": 0, "max_lines": 120}
```
```json
{"action": "read", "name": "some-owner", "resource": "references/checklist.md"}
```

`search` is a case-insensitive literal filter over names and descriptions. `limit` and `compact`
keep the listing small; `resource` addresses a support document relative to the Skill root.

## `mcp` — shared route flow

```json
{"action": "sources"}
```
```json
{"action": "tools", "source": "example-route", "limit": 30}
```
```json
{"action": "schema", "source": "example-route", "tool": "example_tool"}
```
```json
{"action": "call", "source": "example-route", "tool": "example_tool", "arguments": {"query": "x"}}
```

- `sources` is the only authority for module names.
- Skipping `schema` is fine when the exact upstream schema is already known; it is required in
  practice when the argument shape is uncertain, because upstream validation errors are less clear
  than the schema.
- An unscoped `{"action":"tools","query":"…"}` is a literal fallback, not ranking. `null`/omitted
  `limit` returns all matches; a negative `limit` is rejected.
- Never conclude a module has zero tools from a failed discovery; report the failure instead.

## `task_state` + `brief` — resuming a task

Write:

```json
{"action": "plan", "explanation": "review before editing", "scope": "app-review-2026-11",
 "plan": [{"step": "diff", "status": "in_progress"}, {"step": "patch", "status": "pending"}]}
```
```json
{"action": "note", "key": "review.baseline", "value": "abc123", "scope": "app-review-2026-11"}
```

Read back:

```json
{"sections": "saved", "scope": "app-review-2026-11"}
```
```json
{"sections": "notes", "prefix": "review.", "scope": "app-review-2026-11"}
```

- `plan` replaces; it does not append. `"plan": []` clears the saved plan.
- `{"action":"note","key":"review.baseline","value":""}` deletes the key and answers
  `task-local note deleted`.
- If `saved` comes back empty for a scope that should have state, report that the scope has no saved
  state and start fresh. Do not search the filesystem for another scope's state.

## `file_transfer` — protocol detail

Prepare an upload:

```json
{"action": "prepare", "direction": "upload", "path": "/srv/app/artifact.tar", "overwrite": false}
```

Then send sequential `PATCH` requests to the returned ticket URL with:

- `Upload-Offset` — the byte offset already accepted for this transfer;
- `Upload-Length` — the total size;
- a body chunk no larger than the server's per-request chunk cap (16 MiB in the current build).

An offset mismatch answers `409` and returns the authoritative offset; continue from it. The receipt
carries the server-computed SHA-256 — compare it locally. A client-supplied checksum is not accepted.

Prepare a download:

```json
{"action": "prepare", "direction": "download", "path": "/srv/app/report.pdf"}
```

Export for an immutable artifact plus checksum and optional resource link:

```json
{"action": "export", "path": "/srv/app/report.pdf"}
```

Import a file object to a path that must not exist:

```json
{"action": "import", "path": "/srv/app/incoming.bin",
 "file": {"download_url": "https://example.com/f/abc", "file_id": "abc", "mime_type": "application/octet-stream"}}
```

`file` takes exactly `download_url`, `file_id` and the optional `mime_type` and `file_name`; any other
key is rejected. Instead of an object it may be the string `"staged:<name>"`. The server only makes
an outbound HTTPS GET, and it checks the URL rather than who issued it: the scheme must be `https`
on port 443 with no user info, and the host must not be `localhost` or resolve to a private,
loopback, link-local (cloud metadata included) or other reserved address. The check runs again on
the dialed address and on every redirect (at most five), no proxy and no caller credentials are
used, and the body is bounded by `max_file_bytes`.

Operational rules:

- The ticket URL is a capability, not a link to share. Keep it out of chat, issues, docs and logs.
- Prepare and upload in the same working session; tickets expire (20 minutes in the current build).
- `overwrite` defaults to false on `prepare`; `export`/`import` targets are never clobbered.
- A large file should travel as chunks, not as a single `edit_file`/`read_file` body. Text tools are
  not a file-transfer channel.

## `settings` — tuning without a restart

```json
{"max_output_bytes": 1048576, "max_search_entries": 5000}
```
```json
{"reset": true}
```
```json
{"reset": true, "max_output_bytes": 2097152}
```

- Only the fields you send change.
- `reset` restores every hot-tunable field to its built-in default first, then applies the remaining
  fields in the same object.
- Structural settings (work root, auth, Skills root location) are not hot-tunable and survive a
  reset; they are configuration, not runtime knobs.
- Values outside the reported range are rejected with the range in the message. Re-read
  `brief {"sections":"config"}` after a change instead of assuming it took effect.
- Tool names and the tool count are not tunable. Changing the surface requires a different binary,
  so re-list tools after any deployment change instead of assuming the catalogue stayed the same.

## Concurrency checklist

- One `scope` per task; identical scopes serialize writes to the same state file.
- One `git worktree` per agent that edits the same repository, passed as `workdir` or `directory`.
- Shared services, deployment switches and configuration files stay single-writer even when
  worktrees are isolated.
- Read-only inspections can be batched by the client; writes and dependent steps stay ordered.