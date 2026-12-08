# AGENTS.md

## Language

- Write all deliverables in English: commit messages, PR/Issue titles and bodies, review comments, code comments and doc comments, and documents (README, this file).
- Exceptions: quotations, technical identifiers, generated files, external source text, and user-facing strings whose wording is part of a contract (for example the Japanese fork-PR approval comment in `.github/workflows/release.yml`, which a `body-includes` match depends on).
- Commits follow Conventional Commits; branches follow Conventional Branch (`feat/...`, `fix/...`, `docs/...`).

## Overview

`command-relay-mcp` lets an MCP client run commands, manage processes, and read/write files on remote machines.

- **Agent** (`agent/`, entry `agent/cmd`): runs on each controlled machine, connects out to the Gateway over WebSocket, never listens for inbound connections. Runs on Linux and Windows; `command_read` runs in a Landlock sandbox on Linux and in an AppContainer on Windows.
- **Gateway** (`gateway/`, entry `gateway/cmd`): accepts Agent connections and exposes one MCP server (Streamable HTTP at `/mcp`).
- `internal/proto`: JSON-RPC style messages shared by both sides. `internal/backend`: process backends (Linux plain and Landlock sandbox for `command_read`, Windows with Job Objects and PowerShell, plus the Windows AppContainer sandbox for `command_read` in `sandbox_windows.go` and `appcontainer_windows.go`; `readroots.go` and `sandbox_env.go` are untagged pure helpers). `internal/selfupdate`: Agent auto-update from GitHub Releases (Linux re-execs in place, Windows runs a detached updater that swaps the binary and rolls back). `internal/winsvc`: Service Control Manager helpers (Windows only). `internal/version`: version string injected via `-ldflags`.
- OS-specific code lives in `*_linux.go`, `*_windows.go`, `*_unix.go` and `*_other.go` files next to the shared code (for example `agent/cmd/sandbox_linux.go`, `agent/cmd/platform_windows.go`, `agent/read_query_platform_windows.go`). Keep pure helpers in untagged files so they are unit-testable on Linux. Check Windows compilation with `GOOS=windows go build ./... && GOOS=windows go vet ./...`.
- `e2e/`: end-to-end tests that run a Gateway and a real Agent in-process. `deploy/systemd/`: user-unit for the Agent.

## Development commands

Go version comes from `go.mod`. There is no Makefile.

```bash
go build ./...
go vet ./...
go test ./...          # CI runs `go test -v ./...`
gofmt -l .             # CI runs `go fmt ./...` and fails on any diff
docker build -t command-relay-mcp .   # Gateway image only
```

CI (`.github/workflows/build.yml`) also runs `systemd-analyze verify --user` on `deploy/systemd/command-relay-agent.service`. Releases: the Gateway image goes to GHCR and the Agent binary (linux amd64/arm64 as tar.gz, windows amd64 as zip) is released with GoReleaser (`.goreleaser.yaml`), both under one version tag (`.github/workflows/release.yml`). Do not commit build output; `dist/` is ignored, so build binaries outside the repo or with `-o /tmp/...`.

## Configuration

Environment variables, read in `gateway/config.go` and `agent/config.go`.

- Gateway: `MCP_LISTEN_ADDRESS` (default `:8080`), `AGENT_LISTEN_ADDRESS` (default `:8081`), `AGENT_SHARED_SECRET`, `DEVICE_REGISTRY_PATH` (default empty = known-device list kept in memory only; when set, the Gateway persists every device that has connected to this JSON file, read in `gateway/config.go`, and refuses to start if the file is corrupt or its directory is unwritable), `AUDIT_LOG_PATH` (default empty = audit records are written to the Gateway's standard log as `gateway: audit: <json>` lines; when set, records are appended as JSON lines to that file with mode 0600, read in `gateway/config.go`, and the Gateway refuses to start if the file cannot be opened).
- Agent: `DEVICE_ID`, `DEVICE_SECRET`, `GATEWAY_URL` (required); `DEFAULT_SHELL`, `STDOUT_BUFFER_BYTES`, `STDERR_BUFFER_BYTES`, `FINISHED_PROCESS_TTL`, `HISTORY_RETENTION`, `AUTO_UPDATE_ENABLED`, `AUTO_UPDATE_INTERVAL` (defaults in `agent/config.go`); `AUTO_UPDATE_RELEASES_URL` (testing aid: replaces the GitHub latest-release endpoint, default empty); `LOG_FILE_PATH` (default empty = stderr; set by `install` on Windows); `HISTORY_DB_PATH` (default `agent-history.db`, read in `agent/cmd/main.go`; set in the systemd unit and by `install` on Windows); `COMMAND_READ_ROOTS` (Windows only, read in `agent/config.go`, also copied into the Windows service environment by `install`: semicolon-separated absolute existing directories that narrow the `command_read` scope; empty means the root of every fixed local drive; an invalid entry disables `command_read`). The Windows sandbox grant state is kept in `sandbox-grants.json` next to `HISTORY_DB_PATH`. `DEFAULT_SHELL` accepts single or double quotes for paths with spaces and defaults to `/bin/bash -lc` on Linux and to `pwsh`, else `powershell`, on Windows.

## Conventions

- Tests sit next to the code as `*_test.go`; cross-component behavior goes in `e2e/`.
- Comments explain intent or constraints that the code cannot show; do not restate what the code does. Keep comments in sync when behavior changes.
- Execution history stores metadata only; stdout/stderr are never persisted.
- AppContainer tests are `*_windows_test.go` files that run on `windows-latest` in CI. They must prove network denial with a native program (`curl.exe`) plus controls, because PowerShell in the container is ConstrainedLanguage and a .NET probe would fail for that reason alone.

## Security-relevant facts (as enforced by the code)

- `/mcp` has **no authentication**. Anyone who can reach it can run commands on every connected Agent. Protect it with network or reverse-proxy access control; it listens on a separate port from `/agent/ws` so only the MCP port needs to be exposed.
- Agents authenticate to the Gateway with a shared secret, compared in constant time; an empty `AGENT_SHARED_SECRET` rejects every Agent.
- `command_exec` and the process/file tools are unrestricted: file paths are cleaned (`..` resolved) but not fenced to any directory, and the Agent runs with its own user's permissions. Do not describe path validation as an access-control boundary.
- `command_read` runs inside a Landlock sandbox (read-only filesystem, write only to a per-invocation scratch dir and `/dev/null`) in new user and network namespaces. If the sandbox is not available the call returns an unsupported error, and a sandbox setup failure is reported as `sandbox_violation`; it never falls back to running unsandboxed.
- On Windows, each `command_read` call runs in an AppContainer (profile `command-relay-read`, no capabilities, so no network including loopback and DNS) inside a kill-on-close Job Object. It writes only to a per-call scratch directory (path in `RC_SANDBOX_SCRATCH_DIR`; Windows forces `TEMP`/`TMP` to the profile's read-only storage folder). Reads are whatever inheritable read ACEs the Agent granted to the AppContainer-only SID at startup on the roots of fixed drives (or `COMMAND_READ_ROOTS`); `uninstall` removes them. The Agent also adds ACEs for that SID on its window station, desktop and the null device (memory-only objects, re-applied at start). Any setup failure returns `backend.ErrSandboxSetup` from `Start`, mapped to `sandbox_violation`, and the backend has no code path that starts a process without the AppContainer token. The startup probe runs `exit 0` for non-PowerShell shells and, for PowerShell, a core cmdlet (`$ErrorActionPreference='Stop'; Write-Output ok | Out-Null; exit 0`, `backend.ProbeCommand`); if it does not exit 0 (for example a LocalSystem service cannot start PowerShell in the container), `CommandRead` is false and the call returns unsupported; it never falls back to unsandboxed execution.
- Known differences from the Linux sandbox:
  - Reads are limited to where the grant propagates: protected DACLs, explicit denies, and objects whose DACL the account cannot change stay unreadable.
  - PowerShell runs in ConstrainedLanguage in the container: no .NET method calls, and `New-Object` of non-core types fails.
  - Output is not UTF-8 (console code page).
  - Writes to `%TEMP%` fail.
  - A LocalSystem service cannot use `command_read` with PowerShell.
  - `uninstall` only deletes the invoking account's profile.
  - Every process a command started is killed when its shell exits (the scratch directory is removed then); on Linux a detached descendant can outlive the command.
  - PowerShell 7.4.x cannot load its core cmdlets in the container unless the drive root directory is readable for the sandbox SID; the default read scope satisfies that, a narrowing `COMMAND_READ_ROOTS` may not. The Windows probe therefore runs a core cmdlet (`ProbeCommand`) so that case disables `command_read` instead of leaving it broken.
- The git/docker/systemd/tmux/GitHub read-only tools accept typed selectors and bounded limits only, never a shell command or executable path.
- `scheduled_tasks` (Windows only, `read.query` operation `scheduled_tasks`) accepts only a bounded `limit`, never a name, path or command, and returns task metadata only: no actions, command lines, principals or XML. It sees only the tasks the Agent's account may read, so it is not an access-control boundary and reports `visible_count`, `unreadable_folders` and `unreadable_tasks` instead of a total. The `go-ole` dependency is imported only from `*_windows.go` files and is absent from the Linux Agent and the Gateway.
- `file_search` (Agent method `file.search`) and `content_grep` (`content.grep`) are read-only, accept typed selectors and bounded limits only (never a shell command, executable path or ripgrep flag), do not follow symlinks below `root`, and can read anything the Agent's user can read; `root` is cleaned and resolved but not fenced to a directory, so they are not an access-control boundary. `content_grep` has a `backend` selector (`auto`, `ripgrep`, `builtin`): the ripgrep backend runs the first `rg` found on the Agent's `PATH` with a fixed argument vector (`--no-config`, `RIPGREP_CONFIG_PATH` removed from the environment, pattern and glob passed as `--regexp=`/`--glob=` values), `ripgrep` never falls back to the built-in matcher, `auto` falls back only when `rg` is missing or cannot be started, and the result's `backend` field reports which one ran. The byte cap `max_bytes_scanned` is exact only for the built-in matcher; for ripgrep the 20-second timeout is the hard bound.
- `file_download` (Agent method `file.download`) is read-only, accepts typed parameters only (path, download_id, offset, max_bytes, encoding; never a shell command or executable path), can read anything the Agent's user can read, and is not an access-control boundary; its start call hashes the whole file, chunks are at most 2 MiB decoded, `encoding` is only `identity` or `gzip`, and it shares the snapshot table (16 entries, 5 minute idle expiry) with `file_read` snapshot reads, so open downloads cannot hold file handles indefinitely.
- `tmux_send`, `tmux_new_session` and `tmux_kill_session` are mutating and also never accept a shell command or executable path: `tmux_send` targets a pane by exact ID, checks key names against an allowlist (tmux would type an unknown name as literal text), and passes text after `--`. Typing into a pane is equivalent to `command_exec`, so do not describe these tools as an access-control boundary.
- `device_update_check` (Agent method `update.check`) takes no parameters: it only triggers the Agent's own update check against the fixed release endpoint, with the same checksum verification as the periodic path, and cannot select a version, URL or path. It is not an access-control boundary. The Gateway bounds and validates the update status an Agent reports (state values, 512-byte text fields) before storing or returning it.
- The Gateway audit log (`gateway/audit.go`, wired in `NewMCPServer` in `gateway/mcptools.go`, `runBatch` in `gateway/batch.go` and `gateway/cmd/main.go`) is append-only and holds one JSON line per tool call: one per expanded call for `batch_call`, and `batch_call` itself only when it fails as a whole. Each record has time, client, tool, device_id, duration_ms, outcome and error_code, plus the command (truncated to 512 bytes) for `command_exec`/`command_read`/`process_start`, the path for file tools, search tools and `directory_create` (`file_move` also dest_path), and pane_id or session for tmux tools. It is an allowlist: env values, file contents, write payloads, `process_write` data, `tmux_send` text and grep patterns are never recorded, so `tmux_send` typing is a known gap. The client name is self-reported (client info, else HTTP User-Agent, else `unknown`) and is not an identity. `batch_call` dispatches through a second middleware-free server so a client cannot name itself out of the audit. A failed audit write never fails a tool call (the error is logged); the write is synchronous, so a stalled destination slows calls. Rotation is the operator's job.
- Agent self-update verifies the release archive against the release's `*_checksums.txt` asset (matched by that suffix, SHA-256) before replacing the binary.
- Never commit secrets (`DEVICE_SECRET`, `AGENT_SHARED_SECRET`, tokens) or log their values.
