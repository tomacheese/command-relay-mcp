# AGENTS.md

## Language

- Write all deliverables in English: commit messages, PR/Issue titles and bodies, review comments, code comments and doc comments, and documents (README, this file).
- Exceptions: quotations, technical identifiers, generated files, external source text, and user-facing strings whose wording is part of a contract (for example the Japanese fork-PR approval comment in `.github/workflows/release.yml`, which a `body-includes` match depends on).
- Commits follow Conventional Commits; branches follow Conventional Branch (`feat/...`, `fix/...`, `docs/...`).

## Overview

`command-relay-mcp` lets an MCP client run commands, manage processes, and read/write files on remote machines.

- **Agent** (`agent/`, entry `agent/cmd`): runs on each controlled machine, connects out to the Gateway over WebSocket, never listens for inbound connections. Runs on Linux and Windows; the Landlock sandbox for `command_read` is Linux-only.
- **Gateway** (`gateway/`, entry `gateway/cmd`): accepts Agent connections and exposes one MCP server (Streamable HTTP at `/mcp`).
- `internal/proto`: JSON-RPC style messages shared by both sides. `internal/backend`: process backends (Linux plain and Landlock sandbox for `command_read`, Windows with Job Objects and PowerShell). `internal/selfupdate`: Agent auto-update from GitHub Releases (Linux re-execs in place, Windows runs a detached updater that swaps the binary and rolls back). `internal/winsvc`: Service Control Manager helpers (Windows only). `internal/version`: version string injected via `-ldflags`.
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

- Gateway: `MCP_LISTEN_ADDRESS` (default `:8080`), `AGENT_LISTEN_ADDRESS` (default `:8081`), `AGENT_SHARED_SECRET`, `DEVICE_REGISTRY_PATH` (default empty = known-device list kept in memory only; when set, the Gateway persists every device that has connected to this JSON file, read in `gateway/config.go`, and refuses to start if the file is corrupt or its directory is unwritable).
- Agent: `DEVICE_ID`, `DEVICE_SECRET`, `GATEWAY_URL` (required); `DEFAULT_SHELL`, `STDOUT_BUFFER_BYTES`, `STDERR_BUFFER_BYTES`, `FINISHED_PROCESS_TTL`, `HISTORY_RETENTION`, `AUTO_UPDATE_ENABLED`, `AUTO_UPDATE_INTERVAL` (defaults in `agent/config.go`); `AUTO_UPDATE_RELEASES_URL` (testing aid: replaces the GitHub latest-release endpoint, default empty); `LOG_FILE_PATH` (default empty = stderr; set by `install` on Windows); `HISTORY_DB_PATH` (default `agent-history.db`, read in `agent/cmd/main.go`; set in the systemd unit and by `install` on Windows). `DEFAULT_SHELL` accepts single or double quotes for paths with spaces and defaults to `/bin/bash -lc` on Linux and to `pwsh`, else `powershell`, on Windows.

## Conventions

- Tests sit next to the code as `*_test.go`; cross-component behavior goes in `e2e/`.
- Comments explain intent or constraints that the code cannot show; do not restate what the code does. Keep comments in sync when behavior changes.
- Execution history stores metadata only; stdout/stderr are never persisted.

## Security-relevant facts (as enforced by the code)

- `/mcp` has **no authentication**. Anyone who can reach it can run commands on every connected Agent. Protect it with network or reverse-proxy access control; it listens on a separate port from `/agent/ws` so only the MCP port needs to be exposed.
- Agents authenticate to the Gateway with a shared secret, compared in constant time; an empty `AGENT_SHARED_SECRET` rejects every Agent.
- `command_exec` and the process/file tools are unrestricted: file paths are cleaned (`..` resolved) but not fenced to any directory, and the Agent runs with its own user's permissions. Do not describe path validation as an access-control boundary.
- `command_read` runs inside a Landlock sandbox (read-only filesystem, write only to a per-invocation scratch dir and `/dev/null`) in new user and network namespaces. If the sandbox is not available the call returns an unsupported error, and a sandbox setup failure is reported as `sandbox_violation`; it never falls back to running unsandboxed.
- The git/docker/systemd/tmux/GitHub read-only tools accept typed selectors and bounded limits only, never a shell command or executable path.
- `tmux_send`, `tmux_new_session` and `tmux_kill_session` are mutating and also never accept a shell command or executable path: `tmux_send` targets a pane by exact ID, checks key names against an allowlist (tmux would type an unknown name as literal text), and passes text after `--`. Typing into a pane is equivalent to `command_exec`, so do not describe these tools as an access-control boundary.
- Agent self-update verifies the release archive against the release's `*_checksums.txt` asset (matched by that suffix, SHA-256) before replacing the binary.
- Never commit secrets (`DEVICE_SECRET`, `AGENT_SHARED_SECRET`, tokens) or log their values.
