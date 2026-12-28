# command-relay-mcp

Run shell commands, manage processes, and read/write files on remote machines through an [MCP](https://modelcontextprotocol.io/) server — so an LLM client (Claude, ChatGPT, etc.) can operate them directly.

## 🏗️ Architecture

- **Agent** — a small process that runs on each machine you want to control. Connects out to the Gateway (optionally [a second one](#connecting-to-a-second-gateway) too) over WebSocket; never listens for inbound connections itself.
- **Gateway** — a single server that Agents connect to, and that exposes one MCP server (Streamable HTTP) for LLM clients to call. Multiplexes many Agents behind one MCP endpoint.

```
LLM client  --MCP (HTTPS)-->  Gateway  <--WebSocket--  Agent (device A)
                                  ^
                                  '-----WebSocket-----  Agent (device B)
```

## Read-only MCP tools

The Gateway exposes focused inspection tools so an Agent can read common state without running an arbitrary command. Each tool selects a fixed operation on the selected device and is marked read-only in MCP metadata:

- **Git:** `git_status`, `git_diff`, `git_log` read a working tree at a supplied repository path. Status disables optional index locks; diff disables external diff and text conversion.
- **Docker:** `docker_ps`, `docker_inspect`, `docker_logs` list containers, show selected state and image fields, or read a bounded log tail. Container logs are limited to 500 lines and at most the last seven days. `docker_stats` takes one resource snapshot of the running containers: `stdout` has one tab-separated line per container (id, name, CPU percent, memory usage / limit, memory percent, network I/O, block I/O, process count) and `limit` is 1 to 500 (default 100), with lines beyond it cut and `stdout_truncated` set. `docker_compose_ls` lists the running Compose projects as the JSON array that `docker compose ls --format json` prints (name, status such as `running(2)`, and config file paths); without the Compose plugin its `exit_code` is non-zero.
- **systemd:** `systemd_status`, `systemd_units`, `journal_query` inspect services and unit logs, and `systemd_timers` lists timers with their last and next run (the text of `systemctl list-timers --all`). `systemd_status`, `systemd_units`, `systemd_timers` and `journal_query` take an optional `scope`: `user` (default, the Agent user's own manager) or `system` (the system manager and journal, as far as the Agent's OS user may read them; reading the system journal usually needs membership of the `adm` or `systemd-journal` group). Journal reads are limited to 500 lines and the last 30 days. On a Windows Agent `scope` is validated but has no effect, `systemd_timers` is unsupported (use `scheduled_tasks`), and the same tools read the Service Control Manager (`systemd_status` needs only the right to connect to it, so a standard-user Agent can use it; `systemd_units` also needs the right to enumerate services, which an account such as a standard-user Agent started by Task Scheduler (batch logon) can lack, so an Agent without it reports `systemd_units` unsupported and a call returns `permission_denied`) and the System, Application, Security and PowerShell Operational event logs (`journal_query`, matching events whose provider or event data names the service).
- **Scheduled tasks (Windows only):** `scheduled_tasks` lists Task Scheduler tasks through the Task Scheduler COM API. `stdout` is JSON with, per task, `name`, `path`, `state` (`unknown`, `disabled`, `queued`, `ready`, `running`), `enabled`, `last_run_time`, `next_run_time` (RFC3339 UTC, `null` when the task never ran or has no next run), `last_result` and `last_result_hex`. `limit` is 1 to 1000 (default 500) and tasks are sorted by path. Only metadata is returned, never task actions or command lines. The Agent sees only the tasks its account may read, so a SYSTEM Agent sees more than a standard-user Agent: `visible_count` is the number of tasks seen, `unreadable_folders` and `unreadable_tasks` count what could not be read, and tasks hidden by ACLs are not counted because the API gives no total. Other Agents return an unsupported error.
- **tmux:** `tmux_sessions`, `tmux_panes`, `tmux_capture` inspect existing sessions and read a bounded pane history without starting a tmux server. `tmux_panes` lists each pane's ID, window name, current command, current working directory, and a trailing dead flag (`0` for a live pane, `1` for a pane whose program has exited under `remain-on-exit`). They return an unsupported error on a Windows Agent.
- **GitHub:** `github_repo`, `github_issue`, `github_pull_request` read repository, issue, and pull request metadata from `api.github.com`. Public resources do not require a token; set `GH_TOKEN` or `GITHUB_TOKEN` in the Agent environment to access private repositories or authenticated API limits.
- **Host processes:** `host_processes` lists every process on a Windows machine, not only the ones the Agent started (`process_list` is unchanged and still lists only those). Each entry has `pid`, `parent_pid`, `name`, `threads`, `working_set_bytes`, `private_bytes`, `cpu_user_ms`, `cpu_kernel_ms` and `started_at`, for all processes including when the Agent runs as a standard user. `path`, `owner` and `command_line` appear only when the Agent could obtain them. A standard-user Agent gets `owner` and `command_line` for its own processes only (`path` is available for most processes); installing with `--account user` gives fuller detail for that user's processes (for example a SteamVR, VRChat or Unity session), and a `LocalSystem` Agent reads more. `command_line` is cut at 2048 bytes (`command_line_truncated`) and can contain secrets passed as arguments. `name` is a case-insensitive substring of the image name and `limit` is 1 to 500 (default 100). Results are ordered by `pid`, `total_matched` counts every match and `truncated` reports a cut result. There is no paging, so narrow `name` instead. It returns an unsupported error on a Linux Agent, and `invalid_request: unknown method: host.processes` on an Agent that predates the tool.
- **Host:** `host_overview` returns a device's OS, hostname, uptime, load average, physical memory, local disk space and Docker/tmux availability in one call (see [Host overview](#host-overview)).
- **Processes:** `process_snapshot` lists the processes running on a device, including ones the Agent did not start, with PID, parent PID, user, CPU, memory, elapsed time and a truncated command line (see [Process snapshot](#process-snapshot)).
- **Screen:** `screen_capture` takes a screenshot of one monitor of a Windows device's interactive desktop, which the Agent cannot capture from its own service session (see [Screen capture](#screen-capture)).
- **Network:** `dns_lookup`, `tcp_probe`, `http_probe` and `listening_ports` answer the usual connectivity questions without a shell (see [Network probes](#network-probes)).

Outputs are bounded, and the Agent accepts only typed selectors and limits for these tools; it does not accept a shell command or executable path. Tools that need a host utility return an unsupported error if that utility is unavailable. Existing `command_exec` and sandboxed `command_read` remain available for other tasks.

### Paging through capped logs

`docker_logs`, `journal_query`, and `tmux_capture` return the newest lines by default. To read more than one page, set `order` to `oldest` for the first page, then pass the previous result's `next_cursor` as `cursor` until `has_more` is false. `order` is `newest` or `oldest`, and a cursor always reads forward from the line after the last one returned. Cursors are opaque and specific to the tool that issued them.

- `docker_logs`: the page size is `tail`. Forward pages merge stdout and stderr into one timestamp-ordered stream in `stdout`.
- `journal_query`: the page size is `lines`. A page cut short by the output limit has no `next_cursor`; repeat the request with fewer `lines`. On every Agent `unit` is optional (on a Linux Agent, omitting it returns entries from all units in the journal selected by `scope`) and `level` takes a journald priority name (`emerg`, `alert`, `crit`, `err`, `warning`, `notice`, `info`, `debug`) and returns that priority or more severe. On a Windows Agent `channel` selects `System`, `Application`, `Security` or `Microsoft-Windows-PowerShell/Operational` (default: System and Application merged). Repeat the same `unit`, `level` and `channel` on every page: a Windows cursor records a position per channel and is rejected if the channels differ. A channel the Agent account cannot read, such as `Security` for a standard user, returns `permission_denied` naming the channel. A Linux Agent returns `unsupported` for `channel`.
- `tmux_capture`: the page size is `lines`, and `has_more` is exact. Cursors are row indexes counted from the oldest retained history row, so they shift if tmux evicts or clears history between calls, and a wrapped line that straddles a page boundary appears as two partial lines. A `next_cursor` from the default newest mode points after the whole visible area, so it can skip rows written later into a pane that is not yet full; start with `order: oldest` to read without gaps.

### Host overview

`host_overview` takes only `device_id` and replaces several separate `command_exec` reads. It is implemented for Linux and Windows Agents; any other Agent returns an unsupported error, and an Agent that predates the tool answers `invalid_request: unknown method: host.overview`. It reads the OS directly and never runs `df`, `free`, `uptime` or any other command (`/proc`, `/etc/os-release` and `statfs` on Linux; Win32 calls on Windows, with no elevation, so the result is the same for a service running as SYSTEM and for a standard user) and returns:

- `os`, `arch`, `hostname`: the Agent's `GOOS` and `GOARCH` and its host name.
- `os_name`, `os_version`: on Windows, for example `Windows 11` and `10.0.26200`; the name is derived from the build number and product type (build 22000 or later is Windows 11; a server edition is `Windows Server`), because the registry `ProductName` still says Windows 10 on Windows 11. On Linux they are `NAME` and `VERSION_ID` from `/etc/os-release`, for example `Ubuntu` and `24.04`; a rolling distribution has no `VERSION_ID`, so `os_version` is omitted there.
- `uptime_seconds`: on Linux from `/proc/uptime`. On Windows from `GetTickCount64`, which includes time spent asleep or hibernating, and with Fast Startup a shutdown does not reset it; only a restart does.
- `load_average` (`one`, `five`, `fifteen`): Linux only; Windows has no load average.
- `memory`: `total_bytes` and `available_bytes` of physical memory (`MemTotal` and `MemAvailable` on Linux).
- `disks`: one entry per local volume with `path`, `fs_type` (Linux only), `total_bytes` and `free_bytes`. `free_bytes` is the space available to the Agent's user, the figure `df` shows as `Avail`, which a disk quota can make smaller than the volume's free space. On Windows there is one entry per lettered fixed drive (for example `C:\`); network and removable drives are skipped, because a network drive can block on an unresponsive server. On Linux `path` is the mount point: kernel pseudo filesystems and `squashfs` images are left out and bind mounts of one device appear once, but `tmpfs` and `overlay` are included, so filter on `fs_type` if you do not want them.
- `disks_incomplete`: `true` when a Linux mount did not answer within 5 seconds (typically a dead network share) and is missing from `disks`; the other fields are still returned. A mount whose earlier probe is still stuck is not probed again, so repeated calls do not pile up blocked probes.
- `docker`, `tmux`: whether the executables are on the Agent's `PATH`, checked on every call (`tmux` is always `false` on Windows).

A field the Agent cannot provide is omitted, not zero-filled, so a missing `load_average` means "unknown" and `uptime_seconds: 0` means a host that has just booted. The tool is read-only, so `batch_call` accepts it as a fan-out. Like the other read-only tools it is not an access-control boundary: the hostname and mount points it returns are also readable through `command_exec`.

### Process snapshot

`process_snapshot` replaces `ps` through `command_exec`. `process_list` shows only the processes the Agent started and tracks; `process_snapshot` shows every process visible to the Agent's user. It is implemented for Linux and Windows Agents; any other Agent returns an unsupported error, and an Agent that predates the tool answers `invalid_request: unknown method: process.snapshot`. It reads the OS directly and never runs `ps` or any other command (`/proc` on Linux; the Toolhelp snapshot, process times, token and `ProcessCommandLineInformation` on Windows, with no elevation) and never signals or otherwise touches a process.

Parameters besides `device_id`:

- `filter`: a case-insensitive substring of the command line (of the process name when it has no command line), at most 256 bytes. It is a plain substring, never a regular expression, and sees the first 32 KiB of the command line.
- `sort`: `pid` (default, ascending), or `cpu`, `memory`, `elapsed` (each descending). Ties and processes without that value are ordered by PID, with the ones lacking the value last.
- `limit`: 1 to 1000, default 100. Any other value is an `invalid_request` error.

Each process in `processes` has `pid`, `ppid`, `name`, `user` (on Windows `DOMAIN\name`), `command` (the command line, cut to 512 bytes at a UTF-8 boundary, with `command_truncated: true` when cut), `cpu_seconds` (cumulative user plus system time), `cpu_percent`, `rss_bytes` and `elapsed_seconds`. `cpu_percent` is the lifetime average, `cpu_seconds` divided by `elapsed_seconds` like `ps` `%cpu`, so it can exceed 100 on several cores and is not the current load; take two snapshots and compare `cpu_seconds` for that. A field the Agent cannot provide is omitted, not zero-filled.

The result also has `matched_count` (visible processes that passed the filter, before `limit`), `truncated` (`true` when `limit` cut the list) and `unreadable_count` (visible processes whose command line could not be read, counted before the filter). Only processes visible to the Agent's user are listed (for example a `/proc` mounted with `hidepid` hides other users' processes), so there is no host-wide total. On Windows a process the account cannot open is listed by name only and counted as unreadable, except System Idle Process and System, which have no command line; command lines need Windows 8.1 or later, and a SYSTEM service sees more processes than a standard user. On Linux kernel threads and zombies have no command line and are not counted as unreadable.

The tool is read-only, so `batch_call` accepts it as a fan-out. Command lines can contain secrets passed as arguments, so, like `ps`, it is not an access-control boundary. Nothing is persisted, and the audit log records only the device for this tool, never the filter.

### Screen capture

`screen_capture` returns a screenshot of one monitor as an image content block, plus structured metadata. It is implemented for Windows Agents in both install modes: `LocalSystem` (the `install --account system` default) and a user account (`install --account user`). A Linux Agent returns `unsupported` with the reason. `devices_list` shows `tools.screen_capture` per device: `supported: true` for both Windows modes, with the reason `normal desktop only: ...` for a user-account Agent, and `supported: false` with a reinstall reason for a user-account Agent whose capture helper was never registered (reinstall it with `install --account user`; a call to such an Agent answers `capture_helper_unavailable`). An Agent that predates the tool answers `invalid_request: unknown method: screen.capture`.

The Agent service runs in session 0, which has no desktop to capture, and only a SYSTEM process can start another process in the interactive session. How a capture reaches the desktop therefore depends on the install mode:

- **LocalSystem:** per call, the Agent starts its own executable as a short-lived helper in the active console session and reads one JSON document from the helper's stdout pipe. Nothing is written to disk and nothing stays running. It also captures the secure desktop (see `desktop` below).
- **User account:** `install --account user` registers the Agent executable with the hidden argument `--screen-capture-resident` under `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, so it starts at the next logon of that account and stays resident in the interactive session (its console window closes at start, so a brief flash is possible). The Agent service asks it over the named pipe `\\.\pipe\command-relay-screen-<session id>`, which only the same account and SYSTEM can open; the Agent also checks that the pipe is served by its own account's process in the console session before sending anything. A resident helper restarts itself when the installed binary is replaced by an update. A user-account install that predates this feature needs `uninstall` and `install --account user` again, because the registration is written by `install`, and a logon (or starting the executable with `--screen-capture-resident` in that session) to start the helper. `uninstall` stops the helper and removes the registration of the account that runs it, so run it as the account that ran `install`. This mode captures the normal desktop only.

The helper is per-monitor DPI aware in both modes, so a scaled display is not cropped.

Arguments: `monitor` is `primary` (default) or a 0-based index; monitors are ordered by left edge, then top edge. `max_width` (160 to 7680, default 1920) downscales the image keeping the aspect ratio and never upscales. `format` is `jpeg` (default) or `png`; `quality` (1 to 100, default 80) applies to `jpeg` only and is rejected with `png`. The encoded image is limited to 4 MiB, above that the call fails with `screenshot_too_large`.

The structured content has `format`, `mime_type`, `desktop`, `session_id`, `monitor` and `monitors` (`index`, `primary`, `left`, `top`, `width`, `height` in physical pixels), `dpi_scale_percent`, `original_width`, `original_height`, `width`, `height` and `bytes`. `desktop` is `default` for the user's normal desktop and `secure` for the Winlogon desktop, which is what shows while the session is locked, at the logon screen (nobody logged on) and during a UAC prompt. The secure desktop is captured with a SYSTEM-token helper and can show credential dialogs and account names.

Errors: `no_interactive_session` when the machine has no console session (and, for a user-account Agent, when nobody is logged on to it), `secure_desktop_active` when a user-account Agent is asked while the lock screen or a UAC prompt is showing, `capture_helper_unavailable` when a user-account Agent's resident helper is not running in the console session (not registered, not started since logon, or another account is logged on), `capture_failed` with the cause, `timeout` after 20 seconds, `invalid_request` for bad arguments or a monitor index that does not exist (the message gives the monitor count).

The tool is read-only: it never sends input, moves windows or changes the desktop (see [GUI input tools](#gui-input-tools-windows) for that). It is not an access-control boundary, because `command_exec` is already unrestricted. `batch_call` returns only the metadata for this tool, not the image, so call it directly. The audit log records only the device.

### Network probes

The four network tools replace the `command_exec` calls that connectivity troubleshooting repeats. They are read-only, take typed arguments only (no custom request headers or body), and run from the Agent's host with the Agent's permissions, so they can reach any address that host can reach: like the other read-only tools they are not an access-control boundary. An Agent that predates them answers `invalid_request: unknown method: network.<name>`.

A probe that ran and failed is returned as data, not as a tool error: the result has `ok: false` and `error` with a `kind` (`timeout`, `not_found`, `refused`, `unreachable`, `tls` or `other`) and a `message`. Only invalid arguments are tool errors. `timeout_ms` is 1 to 30000, is enforced on the Agent for the whole probe, and `duration_ms` is the elapsed time.

- `dns_lookup` (`name`, default `timeout_ms` 5000): the addresses the Agent host's resolver returns, in resolver order without duplicates. An IP literal resolves to itself.
- `tcp_probe` (`host`, `port` 1 to 65535, default `timeout_ms` 3000): opens one connection and closes it without sending data. `duration_ms` includes name resolution, and `remote_address` is the address that answered.
- `http_probe` (`url`, default `timeout_ms` 10000): one `GET` to an `http` or `https` URL without credentials. It returns `status_code`, `proto`, `ttfb_ms` (time to the response headers) and `duration_ms`. Redirects are not followed: a 3xx response reports its `Location` as `redirect_target`. Environment proxies are ignored and TLS certificates are verified. The body is read and discarded up to 1 MiB so that `duration_ms` is the total time, and is never returned; `body_truncated` is `true` when that read was cut short. `ok` means a response was received, so a 500 is `ok: true`.
- `listening_ports` (only `device_id`): listening TCP sockets and unconnected UDP sockets with `protocol`, `local_address`, `port` and, when known, `pid` and `process`, sorted and capped at 2000 entries (`truncated`). It reads `/proc/net` and `/proc/<pid>/fd` on Linux and the owner-PID socket tables on Windows and never runs `ss` or `netstat`. `process_info_incomplete` is `true` when some owners may be missing: on Linux an `fd` directory could not be read (typically another user's process) or the 5-second owner scan ran out of time, and on Windows a process name could not be read. On Linux an entry without `pid` and `process` belongs to a process the Agent could not see, such as one in another PID namespace, or to the kernel, even when the flag is `false`; on Windows `pid` is always present and only `process` can be missing. On Linux `process` is the kernel's short command name and a socket shared by several processes is attributed to the lowest pid.

All four are accepted by `batch_call` as fan-outs. The Gateway audit log records only `device_id` for them.

## Filesystem tools

`file_read` returns base64 content with the file's total `size`, the `offset` read from, and `has_more`. Pass `offset` and `max_bytes` (1 to 8 MiB) to read a range, for example the tail of a large log after `file_stat`; without `max_bytes` the rest of the file must fit in 8 MiB.

`file_write` in the default truncate mode replaces a regular file atomically: it writes a synced temporary file next to the target and renames it into place, so a failed write leaves the previous content. The directory must be writable, the target keeps its permission bits but not its owner, and a killed Agent can leave a `.<name>.tmp-*` file behind. `expected_sha256` (hex digest of the decoded content) makes the write fail with `checksum_mismatch`, leaving the target unchanged, when the written content differs. Append mode and non-regular targets such as `/dev/null` are written in place.

### Large file transfers

The MCP endpoint rejects a request body above 4 MiB, so `file_write` cannot carry a large file. `file_upload`, `file_download` and snapshot reads move a file of any size in bounded chunks, verify it with SHA-256, and can be resumed. They need an Agent that supports them: an older Agent answers `file_upload` with `invalid_request: unknown method: file.upload` and returns no `chunk_sha256` or `snapshot_id`.

**Upload.** Choose a unique `upload_id` (1 to 64 characters of `A-Z a-z 0-9 _ -`) and send each chunk of at most 2 MiB with `file_upload`, giving its `offset` (0 first, then the previous offset plus the chunk length). The result's `received` is the next offset and `chunk_sha256` the digest of the chunk sent; an optional `expected_chunk_sha256` rejects a corrupted chunk with `checksum_mismatch`. The chunks accumulate in a temporary file `.<name>.upload-<upload_id>` next to `path`; the destination is not touched until a call with `commit: true` (on the last chunk, or on an empty chunk after it) renames the file into place. `expected_sha256` on the commit call verifies the whole file, and a mismatch fails with `checksum_mismatch` and leaves the destination unchanged. The committed file keeps an existing target's permission bits, and a symlinked destination is followed; a destination that exists but is not a regular file is rejected.

- Re-sending a chunk that was already applied is harmless. A chunk at an offset other than the next one is rejected with `invalid_request` (`offset_mismatch: upload has <N> bytes`), and a call with a non-zero offset for an upload the Agent does not know fails with `unknown upload`.
- To resume after a failure or Agent restart, call `file_upload` with only `path` and `upload_id`. It returns `received` and `sha256`, the digest of the bytes received so far. Compare it with your own digest of that prefix and continue from `received`, or start over with a new `upload_id` if it differs. After a crash the end of the temporary file can be torn, so always pass `expected_sha256` on commit.
- Commit hashes the whole file, which takes time for a very large file. If the commit call times out, check the destination with `file_stat` or a snapshot read instead of retrying blindly.
- A state query for an upload that was already committed returns `received: 0`, the same as an upload that never started.
- An upload temp file that this Agent process created or resumed and that is not touched for 24 hours is deleted by the next `file_upload` call into the same directory, and each deletion is logged. Other files are never deleted, even when their name looks like `.<name>.upload-<id>`. A temp file left by an earlier Agent process is swept only after a client continues it with a chunk or commit call at an offset, and leftovers in a directory that is never uploaded to again stay until removed by hand.

**Download.** To read a large file in chunks without racing a concurrent change, pass `snapshot: true` on the first `file_read` and `snapshot_id` (from the result) with the next `offset` on each later read. Every `file_read` result carries `chunk_sha256`; the read that reaches the end of a snapshot also returns `sha256` of the whole file and ends the snapshot.

- The snapshot holds the file open, so replacing the file with an atomic `file_write` or a rename does not disturb a Linux transfer. A change made in place is detected by comparing size and modification time and fails with `snapshot_changed`; a change that preserves both is not detected, so check the final `sha256` when it matters.
- A snapshot that is idle for 5 minutes, already finished, or lost to an Agent restart fails with `snapshot_expired`; start a new one and compare `sha256`. An Agent holds at most 16 snapshots.
- On a Windows Agent an open snapshot blocks `file_write` (truncate mode), `file_move` and `file_delete` of that file until the snapshot ends.

**`file_download`.** The symmetric counterpart of `file_upload`, built on the same snapshots. Call it with only `path` to start: the Agent pins the file and returns `download_id`, `size`, `mtime` and the whole-file `sha256` (this reads the whole file once to hash it, so it takes time proportional to the size). Then call it with `path`, `download_id` and `offset` (0 first, then the previous offset plus `chunk.length`); `max_bytes` (1 to 2097152, default 2 MiB) sets the chunk size. Each result has a `chunk` with `offset`, `length`, `encoding`, `content_base64`, `chunk_sha256` and `has_more`. The chunk with `has_more: false` ends the download; compare the SHA-256 of the bytes you assembled with the `sha256` from the start call.

- `encoding: "gzip"` compresses a chunk before base64, which helps text such as logs. Always read `chunk.encoding`: a chunk that does not get smaller is returned as `identity`. `length` and `chunk_sha256` always describe the decoded bytes.
- A chunk call can be repeated at any offset while the snapshot is open, so an interrupted transfer resumes by repeating the call. After `snapshot_expired` (idle for 5 minutes, Agent restart, or the download already finished), start again and continue from your offset only if `size`, `mtime` and `sha256` equal those of the first start; otherwise begin from offset 0.
- Change detection, the 16-snapshot limit, the 5 minute idle expiry and the Windows blocking behavior are the same as for snapshot reads, and snapshots are shared between `file_read` and `file_download`. A file modified in place fails with `snapshot_changed`; because that check compares only size and modification time, the final `sha256` comparison is the authoritative one.
- An older Agent answers `file_download` with `invalid_request: unknown method: file.download`.

### Directory archive transfer

`directory_download` and `archive_upload` move a whole directory tree as one tar.gz archive, on top of the chunked, checksummed and resumable transfer of the previous section, so a tool tree or a log directory does not need many per-file calls or hand-built `tar` commands. The Agent packs and extracts the archive itself and never runs `tar`; both tools take typed parameters only. Like the other file tools they can read or write anything the Agent's user can, and are not an access-control boundary.

**`directory_download`.** It is read-only, so `batch_call` fan-out accepts it. Call it with `path` and `max_archive_bytes` (required, at least 1) to start: the Agent packs the contents of the directory (not the directory itself) into a temporary tar.gz in its temp directory and returns `download_id`, `size`, `mtime` and `sha256` of the archive, plus `entries` (archived files and directories), `skipped_symlinks` and `skipped_other`. Packing and hashing take time proportional to the tree size. Then call it with `path`, `download_id`, `offset` and optionally `max_bytes` and `encoding` exactly as for `file_download`; the chunk with `has_more: false` ends the download, and the SHA-256 of the bytes you assembled must equal the `sha256` from the start call. `entries`, `skipped_symlinks` and `skipped_other` are only meaningful in the start result.

- `max_archive_bytes` caps the compressed archive. If it would be exceeded the start call fails with `archive_too_large` and nothing is kept; the result is never a truncated archive. The cap is checked while the archive is written, so the temporary file never grows far past it.
- `exclude` is a list of at most 64 base-name globs (`path.Match` syntax, without `/`, `\`, `{`, `}` or `!`) matched against every entry name at any depth. A matching directory is skipped with everything below it; the root itself is never excluded.
- Symlinks are not archived and are counted in `skipped_symlinks`; devices, FIFOs and sockets are counted in `skipped_other`. A file whose name extraction would reject (for example one containing a backslash on Linux) fails the start call instead of producing an archive that cannot be uploaded. An unreadable file or directory fails the call and names the path.
- A file that changes while it is being packed fails the call with `snapshot_changed`; start again.
- Ownership, timestamps and permission bits are not stored except the executable flag (never set when the source is on Windows).
- The temporary archive is a snapshot: it uses one of the 16 snapshot slots (shared with `file_read` and `file_download`), up to `max_archive_bytes` of disk space, and is deleted when the download finishes, fails, or has been idle for 5 minutes (checked when the Agent next handles any snapshot call). `snapshot_expired` means start again. A `directory_download` id cannot be read with `file_download` or `file_read`, or the reverse. If a start response is lost, the archive it created lives until that idle expiry.
- A killed Agent leaves its `command-relay-dir-*.tar.gz` files in the temp directory until removed by hand.
- An older Agent answers with `invalid_request: unknown method: directory.download`.

**`archive_upload`.** It works like `file_upload` (unique `upload_id`, chunks of at most 2 MiB at `offset`, optional `expected_chunk_sha256`, a state query with only `destination` and `upload_id`, `expected_sha256` on commit) with `destination`, the directory to create, in place of `path`. The chunks accumulate in `.<name>.upload-<upload_id>` next to `destination`. The call with `commit: true` verifies the archive, extracts it into a hidden staging directory `.<name>.extract-<upload_id>` next to `destination`, and renames that directory to `destination`. The result is `file_upload`'s plus `extracted` (`files`, `directories`, `bytes`).

- `destination` must not exist or must be an empty directory that is not a symlink, and its parent must exist; otherwise the call fails with `invalid_request`. An empty destination directory is replaced. Merging into or overwriting existing content is not supported: move or delete the old tree first. Because of the rename, `destination` is either unchanged or complete, never partly extracted.
- Only gzip-compressed tar with regular files and directories is accepted, such as the archive from `directory_download`. The whole extraction fails with `invalid_request` naming the entry, and nothing is written outside the staging directory, when an entry name is absolute or contains a `..` element, an empty element or a backslash (on Windows also a colon, or an element ending in a dot or a space); when an entry is a symlink, hard link, device, FIFO or any other special type, so no link is ever created; when two entries collide; or when the archive is corrupt or exceeds the Agent's limits (200000 entries, 16 GiB of file content, 20 GiB decompressed).
- Files are created as `0644`, or `0755` when the archive marks them executable, and directories as `0755` (both subject to the Agent's umask); ownership, timestamps and other permission bits are not restored.
- After an extraction failure the uploaded archive is deleted, so start over with a new `upload_id`. A `checksum_mismatch` on commit, or a commit cancelled by `timeout`, keeps the uploaded archive so the commit can be repeated. Commit extracts the whole archive inside one call, which takes time for a large archive; if the connection is lost (`execution_unknown`), check `destination` with `file_stat` or `file_list` before retrying, because a state query or a repeated commit for a finished upload fails with `invalid_request` (the destination is no longer empty) and cannot tell success from failure.
- Two commits to the same `destination` never both succeed; the other fails because `destination` is no longer empty. Idle upload temp files are swept as for `file_upload`. A killed Agent can leave `.<name>.extract-<upload_id>` or `.<name>.upload-<upload_id>` next to `destination` until removed by hand.
- An older Agent answers with `invalid_request: unknown method: archive.upload`. The tool is not read-only, so `batch_call` accepts it only as a single call per device, not as a fan-out.

### Search tools

`file_search` and `content_grep` locate files and lines without a hand-built `find` / `grep` / `rg` command. Both are read-only (so `batch_call` fan-out accepts them), take typed selectors only, and never run a shell. Like the other file tools they can read anything the Agent's user can read; `root` is not fenced to a directory, so they are not an access-control boundary. An older Agent answers them with `invalid_request: unknown method: file.search` (or `content.grep`).

- `file_search` (`root`, `name_pattern`, optional `max_results`): regular files whose base name matches a `path.Match` glob (`*`, `?`, `[...]`, case-sensitive). `max_results` is 1 to 1000 (default 100). Hidden files and files a `.gitignore` would exclude are included. Each match has an absolute `path`, `size` and `mod_time`.
- `content_grep` (`root`, `pattern`, optional `glob`, `backend`, `max_matches`, `max_bytes_scanned`): lines matching a regular expression, as `path`, 1-based `line` and `text` (cut to 512 bytes at a rune boundary, `text_truncated` says so). `max_matches` is 1 to 1000 (default 100) and `max_bytes_scanned` is 1 to 1 GiB (default 64 MiB). `glob` restricts the base names searched and accepts only `*`, `?`, `[...]` and literals; `/`, `\`, `{`, `}` and `!` are rejected. Write the pattern in the syntax common to Go RE2 and Rust regex, because both backends run it.
- Both tools skip unreadable directories and symlinks below `root` (a symlinked `root` itself is resolved), and `content_grep` also skips binary files (a NUL byte) and unreadable files; none of these is an error. Results are bounded: `truncated` is `true` and `truncated_by` names the cap that stopped the search (`max_results`, `max_matches`, `max_bytes_scanned`, `entries_visited` for the walk limit of 200000 entries, or `timeout` after 20 seconds). The results found before the cap are still returned.

`content_grep` has two backends, chosen with `backend`, and the result's `backend` field names the one that ran: `auto` (the default) uses ripgrep when the Agent finds `rg` on its `PATH` and otherwise the built-in matcher, `ripgrep` requires ripgrep and returns `unsupported` instead of falling back, and `builtin` always uses the built-in matcher. The result fields are identical for both; the search behavior is not:

| Behavior | `builtin` | `ripgrep` |
|---|---|---|
| `.gitignore` and other ignore files | Not read; ignored files are searched | Honored (`.gitignore` only inside a git work tree, plus `.ignore`, `.rgignore`, parent directories and the global gitignore); the user's ripgrep config file is ignored |
| Hidden files and directories | Searched | Skipped |
| `glob` | Plain base-name filter | ripgrep override: also includes ignored and hidden files whose name matches |
| `max_bytes_scanned` | Hard cap: reading stops exactly at the cap | Best effort: ripgrep reports bytes only for files with a match while running, so it cannot stop a long run over non-matching files early; the 20-second `timeout` is its hard bound |
| A line over 1 MiB | Ends the scan of that file | The line is dropped; a match whose JSON event exceeds 8 MiB (for example a line with very many matches) is dropped too |
| Order of results | Directory walk order (lexical per directory) | Ascending path (`--sort path`); not guaranteed to equal the built-in order |

Choose `builtin` when the answer must not depend on ignore or hidden-file rules or the scan cap must be strict, and `auto` or `ripgrep` for speed on large trees. The Agent runs the first `rg` on its `PATH` with a fixed argument vector (the caller cannot add flags), the same trust assumption as the `git`, `docker` and `tmux` read-only tools.

## tmux input tools

Three tools drive interactive tmux sessions without hand-built `tmux send-keys` shell commands. Unlike the read-only tools they change state, and `tmux_send` types into a pane with the same authority as `command_exec`, so it is not an access-control boundary. They return an unsupported error on a Windows Agent.

- `tmux_send` takes a pane ID from `tmux_panes` (for example `%3`) and an ordered list of `steps`. Each step has exactly one of `text` (typed literally, newlines included, with no shell quoting on the caller side) or `key` (a named key such as `Enter`, `Escape`, `Tab`, `BSpace`, `Up`, `F1`, `C-c`, `M-x`). A request has at most 64 steps, 16384 bytes per text step, and 65536 bytes of text in total. Panes are selected by exact ID only; a missing or dead pane fails with a clear error before anything is sent. Steps are sent one tmux call at a time, so if one fails the error states how many were already sent. A text step longer than 8192 bytes is typed in several tmux calls, so a failure partway can leave a prefix of that step typed, and a concurrent `tmux_send` to the same pane can interleave between the calls. Whether the program in the pane acts on every typed line is up to that program.
- `tmux_new_session` creates a detached session that runs tmux's default shell, optionally in an existing directory `cwd`, and returns the session ID and pane ID. Names may contain letters, digits, underscores, and hyphens, and an existing name is rejected.
- `tmux_kill_session` kills one session selected by its exact name or its session ID (for example `$1`), together with everything running in it.

Sessions created through the Agent belong to the Agent's process tree, so with the shipped systemd unit (`KillMode=control-group`) they end when the Agent service stops or restarts, including a self-update restart.

## GUI input tools (Windows)

Four tools drive the interactive desktop of a Windows device, so a client does not have to place ad-hoc input scripts on the machine. They work in both install modes (`LocalSystem` and a user account) and use the same helper as `screen_capture`. A Linux Agent returns `unsupported`, and `devices_list` shows `tools.window_list`, `tools.window_focus`, `tools.keyboard_send` and `tools.mouse_click` per device: `supported: true` with the reason `refused with a typed error while the secure desktop ... is active; nothing is sent`, or `supported: false` with the reinstall reason for a user-account Agent whose helper was never registered (the same registration as `screen_capture`; a call answers `capture_helper_unavailable`). An Agent that predates the tools answers `invalid_request: unknown method: window.list` (and likewise for the others).

- `window_list` (read-only) lists the visible, uncloaked, titled top-level windows: `handle`, `pid`, `process`, `title`, `rect` (physical pixels, the visible frame), `minimized`, `foreground` and `elevated`, plus the result's `foreground` handle. `process` and `title` are case-insensitive substrings and `limit` is 1 to 200 (default 100).
- `window_focus` brings one window to the foreground, restoring it when minimized. Name it by `window` (a handle) or by `process`/`title` substrings that must match exactly one window (`ambiguous_window` or `window_not_found` otherwise). Success is decided by re-reading the foreground window; if Windows refuses the change the call fails with `focus_failed`.
- `keyboard_send` types `steps` into the window `window`. Each step has exactly one of `text` (typed literally as Unicode, independent of the keyboard layout) or `key` (a chord such as `Enter`, `Ctrl+A`, `Ctrl+Shift+Tab`, `Alt+F4`, `Win+D`: modifiers `Ctrl`, `Alt`, `Shift`, `Win` and one key from letters, digits, `F1` to `F12`, arrows, `Home`, `End`, `PageUp`, `PageDown`, `Insert`, `Delete`, `Backspace`, `Enter`, `Tab`, `Escape`, `Space`; an unknown name is rejected, never typed). At most 64 steps, 4096 UTF-16 units per text step and 16384 in total.
- `mouse_click` clicks at `x`, `y` (physical pixels from the top-left corner of the window's visible frame, which must contain the point) with `button` `left` (default), `right` or `middle` and `clicks` 1 (default) or 2.

Input is delivered only to the window named by `window`, and nothing is focused implicitly: call `window_focus` first. Immediately before every text chunk (16 UTF-16 units) and every chord, the Agent checks that the target is the foreground window and stops with `target_mismatch` otherwise; the message says how many steps and units were already sent, and a modifier that was pressed is always released. A click also requires that the top-level window under the point is the target. A window that does not exist fails with `window_not_found`, and a window whose process runs at a higher integrity level than the helper fails with `target_elevated` (Windows would drop the input silently; `window_list` shows `elevated`). The check is a misdelivery guard, not an authorization check, and a focus change can still happen between the last check and the keystrokes of one chunk.

While the lock screen, the logon screen or a UAC prompt has the input, every one of these tools fails with `secure_desktop_active` and does nothing, in both install modes; input is never injected into the secure desktop, and the Agent itself never uses a SYSTEM token for it (the optional elevated component described below does, for the default desktop only). A `LocalSystem` Agent runs a one-shot helper with the logged-on user's token and hands it the request on stdin, so typed text never appears on a command line (which `process_snapshot` can read); a user-account Agent uses the resident helper over the same pipe as `screen_capture`. Other errors: `no_interactive_session` (no console session or nobody logged on), `capture_helper_unavailable` (a user-account Agent's resident helper is not running), `elevated_input_unavailable` (only with `elevated: true`: the optional elevated component is missing, stopped or not reachable by this account), `timeout` after 20 seconds (also when another capture or input call still holds the single desktop slot, in which case nothing was sent), `input_failed` with the cause, and `invalid_request` for bad arguments. Input calls are never retried: a lost connection reports `execution_unknown`, so check the window with `screen_capture` before repeating.

These tools have the same authority as `command_exec` and are not an access-control boundary. `window_list` is read-only and `batch_call` may fan it out; the other three are not. The audit log records only the device for all four (typed text, handles, titles and coordinates are not recorded).

### Elevated input for credential dialogs (Windows, optional)

Since the January 2026 Windows security update, credential dialogs (for example the passkey picker hosted by `CredentialUIBroker.exe`) ignore input injected from a medium-integrity process, so the tools above cannot dismiss or operate them. `window_focus`, `keyboard_send` and `mouse_click` take an optional `elevated: true` that sends the request through a separate, optional LocalSystem service instead. `window_list` has no such option: it is read-only and already lists elevated windows.

The main Agent is not changed: it keeps running as the user account, so `gh` login state and SSH keys stay usable. Only the small component below runs as SYSTEM.

- **Install** (elevated prompt, after `install --account user`): `command-relay-agent.exe install-elevated-input`. It copies the executable to `%ProgramFiles%\Command Relay Elevated Input\`, creates the service `command-relay-elevated-input` (LocalSystem, automatic start), records the Agent's account and executable path in the service's registry environment, restricts the log directory `%ProgramData%\Command Relay Elevated Input\` to SYSTEM and administrators (the Agent's account may read it) and starts the service. It refuses to run when the Agent service is missing or runs as LocalSystem.
- **Remove or disable** without touching the Agent: `command-relay-agent.exe uninstall-elevated-input` (elevated prompt; the directories stay), or `sc.exe stop command-relay-elevated-input` and `sc.exe config command-relay-elevated-input start= disabled`.
- **Update:** the component is not updated by the Agent's self-update, because a user-writable Agent must not be able to replace a binary that runs as SYSTEM. After upgrading the Agent, run `uninstall-elevated-input` and `install-elevated-input` again from the new executable.
- **Capability:** `devices_list` shows `capabilities.probes.elevated_input`: `available`, `unavailable` with a reason (not installed, not running, another account at the console, registered for another account, a LocalSystem Agent), or `unknown`. `available` means the service runs, a user is logged on to the console and the pipe accepts this Agent; it does not promise that a particular dialog accepts input. Without the component, `elevated: true` fails with `elevated_input_unavailable` (nothing is sent) and everything else works as before. A LocalSystem Agent does not use the component and also answers `elevated_input_unavailable`.
- **Safety rules unchanged:** the target must be named explicitly, `window_focus` comes first, the foreground check before every chunk and chord still applies (`target_mismatch` sends nothing), and the secure desktop (lock screen, logon screen, UAC) still fails with `secure_desktop_active`: the helper refuses any input desktop that is not `Default`.

Threat discussion:

- **What the component accepts, and from whom.** One named pipe, `\\.\pipe\command-relay-elevated-input`, local only, whose ACL admits the Agent's own account and SYSTEM (administrators are not listed). For each connection the service also checks that the client process runs as that account and that its image path is the registered Agent executable, then validates the request strictly and accepts only `window_focus`, `keyboard_send` and `mouse_click` with typed parameters; there is no command, path or executable argument. It exposes no network surface: the Agent still connects out to the Gateway.
- **IPC authentication in both directions.** The Agent asks the Service Control Manager for the process id of the running service and sends nothing until the pipe server is that process, so a process that created the pipe name first (for example before the service started) never receives typed text. The service refuses to deliver input when the console session belongs to another account (fast user switching) or to nobody.
- **What runs as SYSTEM.** Per request the service starts one short-lived helper (its own, administrator-installed copy of the Agent executable) with a SYSTEM token placed in the console session, on the default desktop, with only stdin and stdout inherited. Nothing elevated stays resident between calls.
- **What is logged.** The service writes one line per request to `%ProgramData%\Command Relay Elevated Input\service.log` (client process id, operation, outcome and duration; the outcome is an error kind or a short error message, and a start-up line names the allowed account and the Agent path) and the Agent logs `agent: input op=... elevated=true ...`. Typed text, handles, titles and coordinates are never logged. The Gateway audit log is unchanged (device only).
- **Residual risks.** The elevated path is, by design, as powerful as a remote-desktop host on that machine for windows on the default desktop: if access to the Gateway's MCP endpoint leaks (`/mcp` has no authentication of its own, so this is whatever protects it, such as a tunnel credential), the impact includes operating credential dialogs and elevated windows. Installing the component also lets any process of the Agent's own account use the pipe (the image-path check is weak because the Agent executable sits in a user-writable directory), which that account could not do for credential dialogs before; the component widens this on purpose, so install it only on machines where that trade is acceptable. With the UAC policy "Switch to the secure desktop when prompting for elevation" disabled, the consent dialog is a window on the default desktop and the elevated path can operate it. A secure desktop that appears between the desktop check and the keystrokes is covered by the per-chunk foreground check of the target window.

## Batch calls

`batch_call` runs several independent tool calls in one MCP request and returns one result per call, so a fleet check does not need one round trip per tool and device. Existing tools behave exactly as before.

```json
{
  "calls": [
    {"id": "ps", "tool": "docker_ps", "device_ids": ["pine", "orange", "nuts"]},
    {"id": "list", "tool": "devices_list"},
    {"tool": "file_read", "arguments": {"device_id": "pine", "path": "/etc/hostname"}}
  ],
  "call_timeout_ms": 30000
}
```

- **Entries** are independent and run concurrently (up to 16 at a time). Each has a `tool`, optional `arguments` (validated by that tool's own schema), and an optional caller-chosen `id`. Non-empty `id`s must be unique.
- **Fan-out:** `device_ids` (or `all_devices: true` for every currently connected device) applies one call to many devices, injecting `device_id` into `arguments`. It is allowed only for read-only tools and `command_exec`, so it multiplies `command_exec` reach to every listed device; `/mcp` has no authentication, so keep it behind network access control.
- **Results** are in entry order, then target order. Each has `index`, the entry's `id` (if given), `tool`, `device_id` (when known), and `status`: `ok` (with `result`), `error`, or `offline` (with `error.code` and `error.message`). A device that is offline, times out, or fails never discards the other results. The Gateway only knows connected devices, so `offline` is reported for a `device_id` you name; `all_devices` lists only connected ones.
- **Timeouts:** `call_timeout_ms` (at most 86400000, i.e. 24 hours) bounds each call (reported as `error` with code `timeout`; a timed-out `command_exec` may still be running on the device; a transport timeout never ends it, and only `kill_on_timeout: true` on the call itself makes the Agent end the tree when its own `timeout_ms` elapses). Without it a call that never answers keeps the response waiting.
- **Limits:** at most 100 entries and 300 expanded calls per request; a violating request, a duplicate `id`, or a negative `call_timeout_ms` is rejected before anything runs. An invalid single entry (unknown tool, `batch_call` nested, fan-out of another mutating tool, bad arguments) fails only itself with `invalid_request`.

## Choosing `kill_on_timeout`

> **Breaking change:** `kill_on_timeout` is a required argument of `command_exec` (synchronous and `async`) and `process_start`. A call without it, or with `null`, is rejected with `invalid_request` before anything starts, and so is a `batch_call` entry without it. Migration: add `"kill_on_timeout": false` to every existing call to keep the previous behavior, or `true` to end the process tree on timeout. Upgrade the Gateway first: an older Gateway cannot send the argument, so a newer Agent would reject every call, and a newer Gateway talking to an older Agent works but cannot get `true` honored until the Agent is updated.

A synchronous `command_exec` whose `timeout_ms` elapses (or whose request is cancelled before the command ends) used to leave the command, and everything it started, running on the device. The argument makes that an explicit choice:

- `true`: the Agent ends the whole process tree before it replies (the process group on Linux, the Job Object on Windows: SIGTERM, then SIGKILL after at most one second on Linux; on Windows Ctrl+Break is sent first, which only console applications attached to the Agent's console receive, and the job is then killed after at most one second, so a service Agent kills it at once). The result carries `timed_out: true`, no `exit_code`, `tree_terminated: true` and `terminated_processes`, the number of processes alive when termination started (omitted when the platform cannot tell). The same two fields are stored in the execution history and returned by `execution_get` and `execution_list` (as `tree_terminated` and `terminated_processes`, in snake_case beside the existing untagged field names of that object), and `process_terminate` reports and records them too. Because the Agent waits for the termination before it replies, a timed-out call can reply up to about three seconds after `timeout_ms` (the one-second grace plus the history write); if the termination itself fails, the failure is only logged on the Agent and the result simply has no `tree_terminated`.
- `false`: nothing is killed. The process keeps running after the timeout and can be followed with `process_read`, `process_wait` and `execution_get`, and ended deliberately with `process_terminate`.

Rule of thumb for callers:

- Use `true` for work that is safe to cut off at any point: reads, queries, one-shot aggregation or analysis scripts, builds that can be rerun.
- Use `false` for work that must be allowed to keep running or finish on its own. That covers executions you leave running on purpose (for example `nohup ... &` with a log you poll later) and executions that would break or be left half-done if they were forcibly ended partway: writes, updates, migrations, backups, installs and similar state-changing work.
- With `async: true` and with `process_start` there is no timeout, so the value has no effect there, but it is still required: state the intent with the same rule. End such a process with `process_terminate`.

Limits: on Linux a process that has left the process group (for example through `setsid`) is not reached by `true`; on Windows nothing the command starts can leave the job. `command_read` does not take the argument and rejects a non-null value. A command that finishes before `timeout_ms` is never touched, so a descendant it deliberately left running keeps running. The wait ends only when the command has exited and its output has been captured, and a descendant that still holds stdout or stderr open delays that by up to two seconds, so with a `timeout_ms` below two seconds such a command can count as timed out, and `true` then ends the descendant as well.

## Long-running commands

A synchronous `command_exec` holds the MCP request open until the command exits or `timeout_ms` elapses. For commands that outlast the request lifetime, call `command_exec` with `async: true`: it returns immediately with `process_id` and `execution_id`, and `timeout_ms` does not apply. If the Agent cannot write the history row, the process still runs but the result has no `execution_id` and carries `history_error` instead: `execution_get` cannot find it, so follow it with `process_read` by `process_id`. A synchronous `command_exec` or `command_read` reports a failed history write the same way: `history_error` replaces `execution_id`, and the command's output is in the result. If only the end could not be recorded, `execution_id` stays and `history_error` is also set, because `execution_get` may then show the execution as unfinished. `command_read` does not support `async`.

Poll `execution_get` with `include_output: true` to follow the command. Its `process` block reports `state` (`running`, `exited`, or `unavailable` once the Agent no longer holds the process) and `exit_code`, and returns `stdout`/`stderr` from `stdout_offset`/`stderr_offset` (default 0), at most `max_bytes` each. Pass the returned `next_stdout_offset`/`next_stderr_offset` back on the next call and no byte is delivered twice. A chunk does not end inside a UTF-8 character that is still arriving or cut by `max_bytes`: the incomplete bytes are left for the next poll (unless `max_bytes` is smaller than one character, in which case the partial bytes are returned so the poll still advances), so `next_*_offset` can be a few bytes short of the end of the chunk, and they are delivered as they are once the process has exited. `stdout_dropped_bytes`/`stderr_dropped_bytes` count bytes that were already evicted from the Agent's output buffer (`STDOUT_BUFFER_BYTES`/`STDERR_BUFFER_BYTES`) before they were read. The command is finished and its output is whole when `output_complete` is `true`: `state` is `exited`, `has_more_output` is `false`, and the buffers never evicted a byte. Once any byte has been evicted `output_complete` stays `false` for good, even for a poll whose own dropped-byte counts are zero.

Output stays readable for `FINISHED_PROCESS_TTL` after the process exits, and the history row for `HISTORY_RETENTION` after it finished (after it started, if it never finished and the Agent no longer holds the process); a running command always keeps its row. While the process is still known, `execution_get` reports `ended_at` and `exit_code` from the process even if the history row has not caught up yet. Both retention periods are reported as `output_retention_seconds` and `history_retention_seconds` in the async start result and the `process` block. Use a Gateway and Agent of the same version: an Agent that predates this feature ignores `async` and runs the command synchronously.

## Waiting instead of polling

`execution_wait` and `tmux_wait` block inside one call until a condition holds, so a client that cannot be re-invoked by a server notification does not have to poll `execution_get` or `tmux_capture` every few seconds. Polling keeps working unchanged; these tools are an alternative. Both are read-only, work with any Agent version, and need a Gateway that has them.

- **`timeout_ms` is required and capped at 50000 (50 seconds).** A larger value is lowered to the cap, and a missing, zero, or negative value is rejected. Every result has `waited_ms`, the time the call actually took.
- **A timeout is a normal result, not an error.** It carries the current state so the caller can decide whether to wait again. A wait never kills the process or sends a key.
- `execution_wait` (`device_id`, `execution_id`, `timeout_ms`) returns the execution as `execution_get` does, plus `finished` (the execution has an end time, with `exit_code` and `ended_at` in `execution`) and `timed_out` (the call reached its limit while the process was still running). If neither is true, the Agent no longer holds the process although the history row has no end. It returns no output: read it with `execution_get` and `include_output: true` afterwards.
- `tmux_wait` (`device_id`, `pane_id`, `pattern`, `timeout_ms`, optional `lines`) returns `matched` once the plain substring `pattern` (1 to 1024 bytes) is in the newest `lines` lines of the pane (default 100, at most 500, as in `tmux_capture`), or `timed_out` with the latest `capture` at the limit. Text already in the pane counts, so it can match at once, and a capture marked `stdout_truncated` can hide text. A failed capture, such as a missing pane, returns at once with `matched` and `timed_out` both `false` and the capture's own `exit_code`. The Gateway polls the pane every 500 ms. A Windows Agent returns the same unsupported error as `tmux_capture`.
- The Gateway serves MCP statelessly, so it does not learn that a client gave up: an abandoned wait runs until its limit, at most 50 seconds.

## 🚀 Installation

### Gateway

> ⚠️ **`/mcp` has no authentication.** Anyone who can reach it can run commands on every connected Agent. Do not expose it to an untrusted network without your own reverse-proxy-level access control. `/mcp` (`MCP_LISTEN_ADDRESS`, default `:8080`) and `/agent/ws` (`AGENT_LISTEN_ADDRESS`, default `:8081`) listen on separate ports, so you can expose only the `/mcp` port through a public tunnel while keeping the Agent port scoped to Agents only.

Published to GHCR on every merge to `master`:

```bash
docker run -p 8080:8080 -p 8081:8081 \
  -e AGENT_SHARED_SECRET=secret \
  ghcr.io/tomacheese/command-relay-mcp:latest
```

See the [Releases](../../releases) page for versioned tags.

#### Known devices

`devices_list` returns every device the Gateway has seen, not only the connected ones. Each entry has `device_id`, `os`, `arch`, `connected`, `agent_version`, `capabilities` and `update`; a device that is offline also has `last_seen_at` (RFC 3339, UTC), the time it last connected or disconnected.

The result also has a `gateway` object describing the Gateway itself: `version`, `started_at` (RFC 3339, UTC), `uptime_seconds`, `connected_devices` and `known_devices`. The Gateway is updated separately from the Agents (Docker or watchtower owns its deployment), so use it to spot a Gateway that is older than its Agents.

- `version_skew` is `true` on a connected device whose `agent_version` differs from `gateway.version`, ignoring one leading `v`. It is omitted otherwise: for an offline device, for an Agent that reports no version, and always when the Gateway is an unreleased build (`gateway.version` is `dev`).
- `capabilities.sandbox` is `{"supported": true}` when `command_read` works on that device, or `{"supported": false, "reason": "..."}` when it does not and the Agent knows why.
- `capabilities.docker` and `capabilities.tmux` report whether the binary is on the Agent's `PATH`. They are omitted when the Agent does not report them (older Agents), so an omitted value means unknown, not unavailable.
- `capabilities.tools` maps a tool name to `{"supported": true}` or `{"supported": false, "reason": "..."}`, so you can see which tools will work on a device without calling them. `reason` explains an unsupported tool, and on a supported one it describes a limit (for example paging in `journal_query` on Windows). Only tools whose support depends on the device are listed; a tool that is not listed has no known device-specific restriction. The whole `tools` object is omitted when the Agent does not report it (older Agents), so an omitted object means unknown, not unsupported. Like the other capabilities it is determined when the Agent starts, so installing or removing a binary later is not reflected until the Agent restarts, and the per-call check always decides.
- `capabilities.probes` holds what the Agent measured on the machine itself, each as `{"value": "...", "reason": "...", "measured_at": "..."}` (`reason` is optional, `measured_at` is RFC 3339, UTC). The Agent measures at start and again every 5 minutes, and `devices_list` never runs a probe; an offline device shows its last measurement. `unknown` means the measurement was inconclusive (the `reason` says why) and is never reported as available.
  - `sudo` (Linux): `available` when `sudo -n true` succeeds for the Agent's user, `unavailable` when it does not (a password is required, the user is not permitted, or sudo is missing), so a `sudo` command through `command_exec` will fail.
  - `interactive_session` (Windows): `console` (a user is logged on at the console), `logon_screen` (the console session has nobody logged on), `remote` (nobody at the console and a remote desktop session is active), `none` (no console session) or `unknown`.
  - `screen_capture_scope` (Windows): what `screen_capture` can capture right now: `normal` (normal desktop only), `normal_and_secure`, `secure_only` (only the logon screen, for a LocalSystem Agent with nobody logged on), `none` or `unknown`. It follows the install mode and the actual state: for a user-account Agent it also needs the registered capture helper running in the console session.
  - `elevated_input` (Windows): whether `elevated: true` can work now: `available`, `unavailable` (the `reason` says why) or `unknown`. See [Elevated input for credential dialogs](#elevated-input-for-credential-dialogs-windows-optional).
  - A probe that does not apply to the Agent's OS, or every probe of an Agent that does not report them (older Agents), is omitted, so an omitted probe means not measured.
- `update` is the Agent's auto-update status (see [Auto-update status](#auto-update-status)); it is always present.
- For an offline device, `capabilities`, `agent_version` and `update` come from its last report and may be stale.

The Agent reports these tools in `capabilities.tools`:

| Tools | Supported when |
|---|---|
| `command_read` | The sandbox works (the reason is the sandbox's, as in `capabilities.sandbox`) |
| `git_status`, `git_diff`, `git_log` | `git` is on the Agent's `PATH` |
| `docker_ps`, `docker_inspect`, `docker_logs`, `docker_stats`, `docker_compose_ls` | `docker` is on the Agent's `PATH` |
| `tmux_sessions`, `tmux_panes`, `tmux_capture`, `tmux_wait`, `tmux_send`, `tmux_new_session`, `tmux_kill_session` | `tmux` is on the Agent's `PATH`; never on Windows |
| `systemd_status`, `systemd_units` | `systemctl` is on the Agent's `PATH`; on Windows (Service Control Manager) `systemd_status` is always on, and `systemd_units` only when the Agent's account may enumerate services (LocalSystem can; a standard-user account started by Task Scheduler (batch logon) cannot) |
| `systemd_timers` | `systemctl` is on the Agent's `PATH`; never on Windows |
| `journal_query` | `journalctl` is on the Agent's `PATH`; always on Windows (Event Log), where `cursor` and `order` oldest are not supported |
| `device_update_check` | Auto-update is enabled on the Agent |

By default the list of known devices lives in memory, so a Gateway restart forgets offline devices. Set `DEVICE_REGISTRY_PATH` to a file path to keep it across restarts; in Docker, mount a volume for that path:

```bash
docker run -p 8080:8080 -p 8081:8081 \
  -e AGENT_SHARED_SECRET=secret \
  -e DEVICE_REGISTRY_PATH=/data/devices.json \
  -v relay-data:/data \
  ghcr.io/tomacheese/command-relay-mcp:latest
```

The file holds device metadata only, never `AGENT_SHARED_SECRET` or any device secret. The Gateway refuses to start if the file exists but cannot be parsed, or if its directory is not writable. Because `/mcp` has no authentication, anyone who can reach it can also see offline devices and Agent versions.

#### Graceful shutdown

On SIGINT/SIGTERM the Gateway stops accepting new MCP calls, waits for in-flight calls to finish, and then disconnects the Agents. The wait is bounded by `SHUTDOWN_GRACE_PERIOD` (a Go duration such as `45s`, default `30s`); calls still running when it expires are cut off, and their callers see a transport error. The Gateway may take up to the grace period plus 5 seconds to exit, so make your supervisor's stop timeout longer (`TimeoutStopSec` for systemd, `stop_grace_period` in Compose, `docker stop -t`). An invalid or non-positive value makes the Gateway refuse to start.

#### Audit log

The Gateway writes one audit record per tool call, so a change on a device can be traced to the call that made it. A `batch_call` produces one record per expanded call instead of one for the batch; the batch itself is recorded only when it fails as a whole (for example an empty `calls` list).

By default the records go to the Gateway's standard log as `gateway: audit: <json>` lines, so the usual Docker log flow collects them. Set `AUDIT_LOG_PATH` to append them to a file instead (one JSON object per line, created with mode 0600); in Docker, mount a volume for that path. The Gateway refuses to start if the file cannot be opened. Rotation and retention are up to you, for example logrotate or Docker log options.

```json
{"time":"2026-12-08T11:04:27.229513785Z","client":"claude-code","tool":"command_exec","device_id":"pine","duration_ms":412,"outcome":"success","command":"systemctl status nginx"}
```

- `time` is RFC 3339 UTC with nanoseconds, taken when the call started. `duration_ms` is the time to the result.
- `client` is the client name the caller reports, else its HTTP `User-Agent`, else `unknown`. The Gateway runs stateless, so there is no handshake to read it from and a client can report any name; treat it as a label, not an identity.
- `outcome` is `success` or `error`. `error_code` is set on an error: an Agent error code such as `device_offline` or `timeout`, `invalid_request` for bad arguments, `tool_error` for any other tool failure, or `protocol_error` for a failure at the MCP level such as an unknown tool.
- `command` (cut to 512 bytes, with `command_truncated` set when it was) appears for `command_exec`, `command_read` and `process_start`. `path` (cut to 1024 bytes) appears for the file tools, `directory_create` and, as the search root, `file_search` and `content_grep`; `file_move` also has `dest_path`. The tmux tools record `pane_id` or `session`.

Only the fields above are ever recorded. Environment values, file contents, upload and write payloads, `process_write` data, `tmux_send` text and `content_grep` patterns are not. That leaves one gap: typing into a pane with `tmux_send` is equivalent to `command_exec`, but only the pane ID is recorded. A command string is recorded as the caller wrote it, so a secret typed inline into a command ends up in the log; keep secrets out of command lines. A failed audit write never fails a tool call: the Gateway logs `gateway: audit: write failed` and the call goes on. The write is synchronous, so a stalled destination slows calls.

#### Auto-update status

Each `devices_list` entry has an `update` object, so you can tell whether an Agent is waiting for its next check or stuck on a failed update without reading logs on the device. The Agent reports it when it connects and again after every state change.

- `update.state` is one of `up_to_date`, `pending` (a newer release was found and the download and install have started), `failed`, `disabled` (`AUTO_UPDATE_ENABLED=false`, a development build, or a Windows Agent that is not running as a service), or `unknown` (an Agent that predates this field, or one that has not finished its first check yet).
- `update.latest_version` is the newest release version the Agent has seen, `update.last_checked_at` is the time its last check finished (RFC 3339, UTC), and `update.last_error` is the error text of the last failed check or install, present only when `state` is `failed`. The error text can contain local file paths. Both free-text fields are cut to 512 bytes.
- After a successful update on Linux the Agent restarts, so the device briefly reports `unknown` and then `up_to_date`. On Windows, a rolled-back update shows up as `failed` after the service restarts on the old binary.

`device_update_check` takes a `device_id` and asks that Agent to run its update check now instead of waiting for `AUTO_UPDATE_INTERVAL`. It returns `{"started": true}` when a check was queued, or `{"started": false}` when one is already running or queued. The outcome is not returned: watch `devices_list` for `pending` and then `up_to_date` or `failed`. The check is the Agent's normal one, so a newer release is verified against its checksum and installed exactly as in the periodic path, and a successful install restarts the Agent. On an Agent with auto-update disabled it fails with `unsupported: auto-update is disabled: <reason>`; on an Agent that predates the tool it fails with `invalid_request: unknown method: update.check`. The tool is not read-only, so `batch_call` accepts it only as a single call per device, not as a fan-out.

### Agent

The Agent runs on Linux (amd64, arm64) and Windows (amd64). Sandboxed `command_read` uses Landlock on Linux and an AppContainer on Windows (see [Sandboxed `command_read` on Windows](#sandboxed-command_read-on-windows) for the differences). Where the sandbox cannot be set up, `command_read` returns an unsupported error and the Agent never falls back to running it unsandboxed.

#### Connecting to a second Gateway

One Agent can stay connected to two Gateways at once. Set `GATEWAY_URL_2` and `DEVICE_SECRET_2` (that Gateway's `AGENT_SHARED_SECRET`) alongside the settings below; `DEVICE_ID` is shared. If `DEVICE_SECRET_2` is missing, or `GATEWAY_URL_2` equals `GATEWAY_URL`, the Agent logs an error, ignores the second Gateway and stays connected to the first. `install` fails in either of these two cases.

- Processes, execution history and transfers are shared: a client of either Gateway can see and control executions started through the other. This is not an access-control boundary.
- Commands inherit the Agent's environment, so a client of either Gateway can read the other Gateway's secret, and with it connect to that Gateway as any `DEVICE_ID`. Connect only Gateways that trust each other's clients to this degree.
- A request is answered on the connection it arrived on and is never resent.
- Self-update is per process: an update drops both connections, whichever Gateway triggered it.
- Do not use two host names that reach the same Gateway; the two connections keep replacing each other.
- To add the second Gateway to an installed Agent without reinstalling, edit its stored settings and restart it. The restart ends the Agent's running processes. A manual edit is not validated, so set `DEVICE_SECRET_2` together with `GATEWAY_URL_2`, and make `GATEWAY_URL_2` differ from `GATEWAY_URL`.
  - Linux: in the `[Service]` section of the installed unit file (`~/.config/systemd/user/command-relay-agent.service`, or under `$XDG_CONFIG_HOME`), remove any existing `Environment=` line that sets either name and add the following two lines unindented and quoted, writing `\` as `\\`, `"` as `\"` and `%` as `%%` in the values (the form `install` writes and `uninstall` reads back). Then run `systemctl --user daemon-reload` and `systemctl --user restart command-relay-agent`.

    ```ini
    Environment="GATEWAY_URL_2=wss://second-gateway.example.com/agent/ws"
    Environment="DEVICE_SECRET_2=secret"
    ```

  - Windows: from an elevated prompt, add `GATEWAY_URL_2=...` and `DEVICE_SECRET_2=...` (upper-case names) to the `REG_MULTI_SZ` value `Environment` of `HKLM\SYSTEM\CurrentControlSet\Services\command-relay-agent`, keeping the existing entries and replacing rather than duplicating an entry of the same name, then restart the service. In PowerShell:

    ```powershell
    & {
      $key = 'HKLM:\SYSTEM\CurrentControlSet\Services\command-relay-agent'
      $new = @{ GATEWAY_URL_2 = 'wss://second-gateway.example.com/agent/ws'; DEVICE_SECRET_2 = 'secret' }
      $old = (Get-ItemProperty -Path $key -Name Environment -ErrorAction Stop).Environment
      $kept = @($old | Where-Object { -not $new.ContainsKey(($_ -split '=', 2)[0]) })
      $added = @($new.GetEnumerator() | ForEach-Object { "$($_.Key)=$($_.Value)" })
      Set-ItemProperty -Path $key -Name Environment -Value ([string[]]($kept + $added)) -ErrorAction Stop
      Restart-Service command-relay-agent
    }
    ```

- On Linux, adding the two settings through a systemd drop-in (`systemctl --user edit command-relay-agent`) also connects the second Gateway, but `uninstall` reads only the unit file, so it does not remove the device from that Gateway, and `install` refuses to run while the drop-in directory exists.
- An Agent older than this feature silently ignores both settings, so after a downgrade only the first Gateway is connected and `uninstall` removes the device only from it.

#### Linux

Download the `command-relay-agent` binary for your architecture from the [Releases](../../releases) page, set the Agent settings in the environment, and install it as a **user** `systemd` service — the sandbox creates its own unprivileged user/network namespaces at runtime, so no elevated systemd identity (`DynamicUser`, root) is needed:

```bash
export DEVICE_ID=my-host
export DEVICE_SECRET=secret
export GATEWAY_URL=wss://gateway.example.com/agent/ws
./command-relay-agent install
```

`install` copies the binary to `~/.local/bin/command-relay-agent`, writes `~/.config/systemd/user/command-relay-agent.service` (mode 0600, because it holds `DEVICE_SECRET` and any `DEVICE_SECRET_2`; `$XDG_CONFIG_HOME` is honoured), runs `systemctl --user daemon-reload` and `enable --now`. `DEVICE_ID`, `DEVICE_SECRET` and `GATEWAY_URL` are required; the other variables listed in [AGENTS.md](AGENTS.md) are copied when set. The unit is rendered from [`deploy/systemd/command-relay-agent.service`](deploy/systemd/command-relay-agent.service), which is embedded in the binary, so only its `Environment=` lines differ from the shipped file. Other subcommands: `uninstall` (stops and disables the unit, tells the Gateway to forget the device, and removes the unit file; the binary and the state directory `~/.local/state/command-relay-agent` stay unless you pass `--purge-data`, which deletes the state directory and the binary file `~/.local/bin/command-relay-agent` but never `~/.local/bin` itself), `start`, `stop` and `status` (prints the unit's active state; exits non-zero only when the unit is not installed). `install` fails when the unit already exists; run `uninstall` first. Run them from a login session so `systemctl --user` can reach your user manager. To keep the Agent running after you log out, enable lingering once: `loginctl enable-linger "$USER"` (`install` prints a reminder when it is off).

Auto-update is enabled by default (set `AUTO_UPDATE_ENABLED=false` to disable it). `AUTO_UPDATE_ENABLED` ignores letter case and surrounding whitespace and accepts `true`/`false`, `1`/`0`, `t`/`f`, `yes`/`no`, `y`/`n`, `on`/`off` and `enabled`/`disabled`; any other value is logged as invalid and disables auto-update. The Agent replaces its own running binary file with the new one, so the binary must live somewhere the user running the Agent can write; the `~/.local/bin` location `install` uses satisfies that. A failed replacement is visible from the Gateway as `update.state: "failed"` with the error in `update.last_error` (see [Auto-update status](#auto-update-status)).

**Existing manual installs** (binary in `/usr/local/bin`, unit copied by hand): `install` refuses to run while the old unit exists. Run `./command-relay-agent uninstall` (it removes the unit file and removes the device from the Gateway's list; the Gateway re-adds it when the new Agent connects), delete the drop-in directory `~/.config/systemd/user/command-relay-agent.service.d` if you used `systemctl --user edit` (it would override the new unit and holds the old secret), then run `install`. The state directory is reused, so the history stays. The old `/usr/local/bin/command-relay-agent` is no longer used and can be deleted.

#### Windows

Download `command-relay-agent_Windows_x86_64.zip` from the [Releases](../../releases) page. The binary is not code-signed, so SmartScreen or Defender may warn about it. Open an elevated (Administrator) PowerShell in the folder with `command-relay-agent.exe`, set the Agent settings, and install the service. The binary installs and runs itself as the service; no wrapper is needed:

```powershell
$env:DEVICE_ID = "my-pc"
$env:DEVICE_SECRET = "secret"
$env:GATEWAY_URL = "wss://gateway.example.com/agent/ws"
.\command-relay-agent.exe install            # LocalSystem (default)
.\command-relay-agent.exe start
```

`install` copies the executable to its install directory, stores the Agent settings (`DEVICE_ID`, `DEVICE_SECRET`, `GATEWAY_URL` are required; the other variables listed in [AGENTS.md](AGENTS.md) are copied when set) as the service's environment, and configures restart after 5 seconds on failure. Other subcommands: `uninstall` (tells the Gateway to forget the device and keeps the install and data directories unless you pass `--purge-data`), `start`, `stop`, `status`, and `run` to run in the foreground for debugging. `install-elevated-input` and `uninstall-elevated-input` manage the optional [elevated input component](#elevated-input-for-credential-dialogs-windows-optional).

**Removing a device (both OS).** `uninstall` first stops the service, then connects to the Gateway with the stored `DEVICE_ID`, `DEVICE_SECRET` and `GATEWAY_URL` and asks it to forget the device, so it no longer appears in `devices_list`; a later connection from the same `DEVICE_ID` registers it again. With a [second Gateway](#connecting-to-a-second-gateway), `uninstall` removes the device from both, each with its own time limit, so a failure on one does not skip the other. The Gateway is told after the stop because a running Agent would reconnect and register itself again. The request is best effort with a 10 second limit: if the Gateway cannot be reached or does not confirm, `uninstall` prints a warning that the Gateway may keep listing the device and carries on. A Gateway that predates this feature ignores the request, so the device stays listed there. `uninstall --purge-data` additionally deletes the data directory and the installed binary after the service is removed: on Windows the canonical install and data directories (a `LocalSystem` install under `%ProgramFiles%` and `%ProgramData%`, a user-account install under `%LOCALAPPDATA%\command-relay-agent\bin` and `...\data`, leaving the empty parent folder); a service whose executable is not in the canonical install directory keeps both directories, with a warning. Windows cannot delete a running executable, so when `uninstall --purge-data` runs from the installed copy everything else is deleted, the executable stays, and the output names the directory to delete afterwards; run it from another copy of the binary to delete everything. A failed deletion is reported and makes `uninstall` exit non-zero even though the service is already removed. Files that `HISTORY_DB_PATH` or `LOG_FILE_PATH` place outside the standard directories are not deleted.

Pick the service account at install time:

| `--account` | Runs as | Install and data directories | Notes |
|---|---|---|---|
| `system` (default) | `LocalSystem` | `%ProgramFiles%\command-relay-agent\`, `%ProgramData%\command-relay-agent\` | Simplest, no password. Highest privilege; the user's `gh` login, git config and SSH keys are not visible because the home directory is the system profile. |
| `user` | The user running `install` | `%LOCALAPPDATA%\command-relay-agent\bin`, `...\data` | Sees that user's `gh` login, git config and SSH keys, like the Linux user service. Pass the password through an environment variable: `$env:RELAY_PASSWORD = "..."; .\command-relay-agent.exe install --account user --password-env RELAY_PASSWORD`. `install` grants the "Log on as a service" right. After a password change, run `uninstall` and `install` again. |

Things to know:

- The default shell is PowerShell 7 (`pwsh`) when it is on `PATH`, otherwise Windows PowerShell 5.1, with UTF-8 console output. `DEFAULT_SHELL` overrides it and accepts quotes for paths with spaces, for example `"C:\Program Files\PowerShell\7\pwsh.exe"`. `cmd.exe` is not supported: non-ASCII output such as Japanese can be garbled even after `chcp 65001`, and the Agent logs a warning at startup when `DEFAULT_SHELL` is `cmd`. Use PowerShell.
- Every process the Agent starts runs in a Job Object that is killed when the Agent exits, so a stopped or crashed Agent leaves no process trees behind. `process_terminate` first sends Ctrl+Break, which only reaches console applications sharing the Agent's console, then kills the whole tree; under the service there is no shared console, so the tree is killed right away.
- A service runs in session 0, so GUI applications started through the Agent do not appear on the desktop.
- The service log is written to `LOG_FILE_PATH` (`agent.log` in the data directory, one rotated generation). `LOG_FILE_PATH` also works on Linux; empty means stderr. While running, the Agent reopens the log file when it is renamed or deleted, so external rotation such as logrotate needs no Agent restart; lines written in the second after a rotation can still land in the old file. On Windows the Agent keeps the file open and locked, so it cannot be rotated from outside while the service runs.
- The service environment, including `DEVICE_SECRET` and any `DEVICE_SECRET_2`, is stored in the service's registry key, which local users can read. Treat the secrets as visible to local users of that machine.
- Auto-update is enabled by default for the service. The updater needs the right to stop and start the service; a `user` account that is not a local administrator usually lacks it, so the update then fails without changing anything and is logged. The update log is `command-relay-agent.exe.update.log` next to the installed binary. A failed update restores the previous binary.

##### Sandboxed `command_read` on Windows

Each `command_read` command runs in an AppContainer (profile `command-relay-read`, no capabilities) inside its own Job Object, and the Agent itself stays unsandboxed. Like the Linux Landlock sandbox it gives a read-only filesystem except a per-call scratch directory, no network access (loopback and DNS included), and never runs the command unsandboxed: if any per-call setup step fails, `command_read` returns `sandbox_violation` and the command does not run; if the startup probe fails, `command_read` returns an unsupported error.

By default the Agent grants the AppContainer-only SID an inheritable read ACE on the root of every fixed local drive when it starts, so the whole filesystem is readable. `COMMAND_READ_ROOTS` (semicolon-separated absolute directories) narrows that scope; an invalid entry disables `command_read` with a log message. The grants are recorded in `sandbox-grants.json` next to the history database, removed again when a root leaves the setting, and removed by `uninstall`. The grantee is only the dedicated SID. Starting the Agent for the first time after enabling this waits for the grants before connecting to the Gateway; the duration is logged.

Differences from the Linux sandbox:

- Reads cover what the grant propagates to. Folders with a protected (non-inheriting) DACL, such as another user's profile, objects with an explicit deny, and anything the Agent's account cannot change the DACL of stay unreadable.
- A `LocalSystem` service cannot start PowerShell (Windows PowerShell 5.1 or PowerShell 7) inside the container, so there `command_read` is unsupported when the default shell is PowerShell. Install with `--account user` to use it. `uninstall` removes the profile of the invoking account only, so the profile folder of a `LocalSystem` service stays behind.
- When the startup probe fails, the Agent log and `capabilities.sandbox.reason` carry the cause: the start or setup error, the exit code (also in hex) with a short stderr excerpt, or a timeout.
- PowerShell 7.4.x cannot load its core cmdlets in the container unless the drive root itself is readable, which the default (all fixed drives) satisfies. With a narrowing `COMMAND_READ_ROOTS` the startup probe notices and disables `command_read` with a log message; use PowerShell 7.6 or newer, Windows PowerShell 5.1, or include the drive root.
- PowerShell (Windows PowerShell 5.1 and PowerShell 7 alike) runs in ConstrainedLanguage mode in the container: .NET method calls and `New-Object` of non-core types fail, so use native programs for such tasks.
- `TEMP` and `TMP` point to a read-only folder and cannot be pointed at the scratch directory. The scratch directory path is in `RC_SANDBOX_SCRATCH_DIR`; a command that writes to `%TEMP%` fails.
- Output is not UTF-8; it stays in the console's code page, so non-ASCII text can be garbled.
- Every process a command started is killed when its shell exits, because the scratch directory is removed then. On Linux a detached descendant can outlive the command.
- To make the null device writable the Agent adds a read/write ACE for the dedicated SID on it, and it adds an ACE for that SID on its window station and desktop (PowerShell needs it to start). Both live in memory only and are re-applied at start.
- A location whose DACL grants write to `ALL APPLICATION PACKAGES` or to the sandbox SID itself would stay writable.

## 🔧 Development

```bash
go build ./...
go vet ./...
go test ./...
docker build -t command-relay-mcp .
```

See [AGENTS.md](AGENTS.md) for contributor and coding-agent guidance.

## 📄 License

[MIT](LICENSE)
