package proto

import (
	"encoding/json"
	"sort"
	"time"
	"unicode/utf8"
)

// Message types identify the kind of JSON payload sent over the wire.
const (
	TypeHello    = "hello"
	TypeRequest  = "request"
	TypeResponse = "response"
	// TypeUpdateStatus is an unsolicited Agent-to-Gateway message carrying
	// the Agent's current auto-update state.
	TypeUpdateStatus = "update_status"
	// TypeProbeStatus is an unsolicited Agent-to-Gateway message carrying
	// the Agent's latest measured probes.
	TypeProbeStatus = "probe_status"
	// TypeDeregister is an unsolicited Agent-to-Gateway message asking the
	// Gateway to forget the device of the session it is sent on.
	TypeDeregister = "deregister"
	// TypeDeregisterAck is the Gateway's reply once the device is removed.
	TypeDeregisterAck = "deregister_ack"
)

// Method names identify the RPC being invoked, e.g. "process.read".
const (
	MethodDevicePing        = "device.ping"
	MethodCommandExec       = "command.exec"
	MethodCommandRead       = "command.read"
	MethodReadQuery         = "read.query"
	MethodProcessStart      = "process.start"
	MethodProcessRead       = "process.read"
	MethodProcessWrite      = "process.write"
	MethodProcessWait       = "process.wait"
	MethodProcessTerminate  = "process.terminate"
	MethodProcessList       = "process.list"
	MethodHostProcesses     = "host.processes"
	MethodExecutionList     = "execution.list"
	MethodExecutionGet      = "execution.get"
	MethodFileRead          = "file.read"
	MethodFileStat          = "file.stat"
	MethodFileList          = "file.list"
	MethodFileWrite         = "file.write"
	MethodFileUpload        = "file.upload"
	MethodFileDownload      = "file.download"
	MethodDirectoryDownload = "directory.download"
	MethodArchiveUpload     = "archive.upload"
	MethodFileMove          = "file.move"
	MethodFileDelete        = "file.delete"
	MethodDirectoryCreate   = "directory.create"
	MethodFileSearch        = "file.search"
	MethodContentGrep       = "content.grep"
	MethodTmuxSend          = "tmux.send"
	MethodTmuxNewSession    = "tmux.new_session"
	MethodTmuxKillSession   = "tmux.kill_session"
	MethodUpdateCheck       = "update.check"
	MethodHostOverview      = "host.overview"
	MethodProcessSnapshot   = "process.snapshot"
	MethodScreenCapture     = "screen.capture"
	MethodWindowList        = "window.list"
	MethodWindowFocus       = "window.focus"
	MethodKeyboardSend      = "keyboard.send"
	MethodMouseClick        = "mouse.click"

	MethodNetworkDNSLookup      = "network.dns_lookup"
	MethodNetworkTCPProbe       = "network.tcp_probe"
	MethodNetworkHTTPProbe      = "network.http_probe"
	MethodNetworkListeningPorts = "network.listening_ports"
)

// mutatingMethods are the methods that change Agent-side state. If the
// transport is lost while one of these is in flight, the Gateway cannot
// tell whether the Agent applied it, so the caller must see
// execution_unknown rather than a plain transport_lost.
var mutatingMethods = map[string]bool{
	MethodCommandExec:      true,
	MethodProcessStart:     true,
	MethodProcessWrite:     true,
	MethodProcessTerminate: true,
	MethodFileWrite:        true,
	MethodFileUpload:       true,
	MethodArchiveUpload:    true,
	MethodFileMove:         true,
	MethodFileDelete:       true,
	MethodDirectoryCreate:  true,
	MethodTmuxSend:         true,
	MethodTmuxNewSession:   true,
	MethodTmuxKillSession:  true,
	MethodWindowFocus:      true,
	MethodKeyboardSend:     true,
	MethodMouseClick:       true,
}

func IsMutatingMethod(method string) bool { return mutatingMethods[method] }

// Protocol-level error codes returned in RPCError.Code.
const (
	ErrDeviceOffline    = "device_offline"
	ErrUnsupported      = "unsupported"
	ErrProcessNotFound  = "process_not_found"
	ErrPermissionDenied = "permission_denied"
	ErrSandboxViolation = "sandbox_violation"
	ErrInvalidRequest   = "invalid_request"
	ErrTimeout          = "timeout"
	ErrTransportLost    = "transport_lost"
	ErrExecutionUnknown = "execution_unknown"
	ErrInternal         = "internal_error"
	// ErrFileTooLarge is returned by file.read when the bytes from offset to
	// the end of the file exceed MaxFileReadBytes and no max_bytes was
	// given; no content is returned in that case.
	ErrFileTooLarge = "file_too_large"
	// ErrChecksumMismatch is returned by file.write and file.upload when the
	// written content does not match an expected checksum; the target is left
	// unchanged.
	ErrChecksumMismatch = "checksum_mismatch"
	// ErrSnapshotChanged is returned by file.read when the file behind a
	// snapshot was modified in place; the snapshot is closed.
	ErrSnapshotChanged = "snapshot_changed"
	// ErrSnapshotExpired is returned by file.read for an unknown, expired or
	// already closed snapshot_id.
	ErrSnapshotExpired = "snapshot_expired"
	// ErrArchiveTooLarge is returned by directory.download when the compressed
	// archive would exceed max_archive_bytes; no archive is kept.
	ErrArchiveTooLarge = "archive_too_large"
	// ErrNoInteractiveSession is returned by screen.capture when the machine
	// has no console session to capture.
	ErrNoInteractiveSession = "no_interactive_session"
	// ErrSecureDesktopActive is returned by screen.capture when the Agent runs
	// as a user account and the secure desktop (lock screen, UAC prompt) has
	// the input, which only a SYSTEM Agent can capture.
	ErrSecureDesktopActive = "secure_desktop_active"
	// ErrCaptureHelperUnavailable is returned by screen.capture when the
	// resident capture helper of a user-account Agent is not reachable in the
	// console session.
	ErrCaptureHelperUnavailable = "capture_helper_unavailable"
	// ErrCaptureFailed is returned by screen.capture when the capture helper
	// failed; the message carries the cause.
	ErrCaptureFailed = "capture_failed"
	// ErrScreenshotTooLarge is returned by screen.capture when the encoded
	// image would exceed MaxScreenCaptureBytes.
	ErrScreenshotTooLarge = "screenshot_too_large"
	// ErrWindowNotFound is returned by the window and input tools when the
	// target window does not exist or is not a visible top-level window.
	ErrWindowNotFound = "window_not_found"
	// ErrAmbiguousWindow is returned by window.focus when the process/title
	// filters match more than one window.
	ErrAmbiguousWindow = "ambiguous_window"
	// ErrFocusFailed is returned by window.focus when the window did not
	// become the foreground window.
	ErrFocusFailed = "focus_failed"
	// ErrTargetMismatch is returned by keyboard.send and mouse.click when the
	// foreground window, or the window under the click point, is not the
	// target. The message says how much was sent before the mismatch.
	ErrTargetMismatch = "target_mismatch"
	// ErrTargetElevated is returned by keyboard.send and mouse.click when the
	// target runs at a higher integrity level than the helper, so Windows
	// would drop the input silently.
	ErrTargetElevated = "target_elevated"
	// ErrInputFailed is returned by the window and input tools for any other
	// helper or OS failure; the message carries the cause.
	ErrInputFailed = "input_failed"
	// ErrElevatedInputUnavailable is returned by window.focus, keyboard.send
	// and mouse.click with elevated set when the elevated input component
	// cannot be used (not installed, not running, not reachable by this
	// account, or the Agent runs as LocalSystem). Nothing was sent; the
	// message names the cause.
	ErrElevatedInputUnavailable = "elevated_input_unavailable"
)

// MaxRPCMessageBytes is the maximum size of a single WebSocket message
// (request or response) between Agent and Gateway, applied via
// (*websocket.Conn).SetReadLimit on both ends. It must stay well above
// every application-level size cap below, since JSON string-escaping
// can inflate a byte stream by up to ~6x in the worst case (every byte
// a control character).
const MaxRPCMessageBytes int64 = 32 << 20 // 32 MiB

// MaxCommandOutputBytes caps stdout/stderr returned by command.exec,
// command.read, and process.read per stream. Larger output must be
// retrieved by paging through process.start + process.read instead.
const MaxCommandOutputBytes = 2 << 20 // 2 MiB per stream

// MaxFileReadBytes caps the raw (pre-base64) bytes file.read returns in one
// response. Without max_bytes a larger remainder is rejected with
// ErrFileTooLarge; with max_bytes it is read as a range.
const MaxFileReadBytes int64 = 8 << 20 // 8 MiB

// MaxFileUploadChunkBytes caps the raw (pre-base64) bytes of one file.upload
// chunk. The Gateway's MCP HTTP handler rejects request bodies above 4 MiB, so
// a base64 chunk must stay well below that, unlike a file.read response, which
// the limit does not cover.
const MaxFileUploadChunkBytes int64 = 2 << 20 // 2 MiB

// Bounds for host.processes. The command line and path caps keep a result
// of HostProcessesMaxLimit rows far below MaxRPCMessageBytes.
const (
	HostProcessesDefaultLimit      = 100
	HostProcessesMaxLimit          = 500
	HostProcessNameMaxBytes        = 256
	HostProcessCommandLineMaxBytes = 2048
	HostProcessPathMaxBytes        = 4096
)

// MaxFileDownloadChunkBytes caps the decoded (pre-compression, pre-base64)
// bytes of one file.download chunk.
const MaxFileDownloadChunkBytes int64 = 2 << 20 // 2 MiB

// Capabilities mirrors the "capabilities" object of the hello message.
type Capabilities struct {
	CommandRead bool `json:"command_read"`
	CommandExec bool `json:"command_exec"`
	Process     bool `json:"process"`
	Filesystem  bool `json:"filesystem"`
	// Docker and Tmux are nil when the Agent does not report them, so
	// older Agents are not mistaken for ones that lack the tools.
	Docker *bool `json:"docker,omitempty"`
	Tmux   *bool `json:"tmux,omitempty"`
	// SandboxUnavailableReason is set only when CommandRead is false and
	// the Agent knows why.
	SandboxUnavailableReason string `json:"sandbox_unavailable_reason,omitempty"`
	// Tools covers only the MCP tools whose support depends on the device,
	// keyed by tool name. A reporting Agent always includes command_read, so
	// a nil map means the Agent predates this field.
	Tools map[string]ToolSupport `json:"tools,omitempty"`
}

// ToolSupport says whether one MCP tool works on a device. Reason explains
// an unsupported tool, and may also describe a limit of a supported one.
type ToolSupport struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
}

const (
	// MaxToolEntries bounds Capabilities.Tools after Sanitized.
	MaxToolEntries = 64
	// MaxToolNameBytes bounds a Capabilities.Tools key after Sanitized.
	MaxToolNameBytes = 64
)

// Sanitized returns c with Tools bounded for storage and output: empty and
// over-long keys are dropped, only the first MaxToolEntries keys in sorted
// order are kept, and each Reason is cut to MaxUpdateTextBytes. The receiver's
// map is not modified because the hello's Capabilities is shared.
func (c Capabilities) Sanitized() Capabilities {
	keys := make([]string, 0, len(c.Tools))
	for k := range c.Tools {
		if k != "" && len(k) <= MaxToolNameBytes {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) > MaxToolEntries {
		keys = keys[:MaxToolEntries]
	}
	if len(keys) == 0 {
		c.Tools = nil
		return c
	}
	clean := make(map[string]ToolSupport, len(keys))
	for _, k := range keys {
		t := c.Tools[k]
		t.Reason = truncateUTF8(t.Reason, MaxUpdateTextBytes)
		clean[k] = t
	}
	c.Tools = clean
	return c
}

// Auto-update states reported in UpdateStatus.State.
const (
	UpdateStateUpToDate = "up_to_date"
	UpdateStatePending  = "pending"
	UpdateStateFailed   = "failed"
	UpdateStateDisabled = "disabled"
	UpdateStateUnknown  = "unknown"
)

// MaxUpdateTextBytes bounds UpdateStatus.LatestVersion and LastError.
const MaxUpdateTextBytes = 512

// UpdateStatus is an Agent's auto-update state.
type UpdateStatus struct {
	State         string `json:"state"`
	LatestVersion string `json:"latest_version,omitempty"`
	// LastCheckedAt is an RFC 3339 UTC time.
	LastCheckedAt string `json:"last_checked_at,omitempty"`
	// LastError is set only while State is UpdateStateFailed.
	LastError string `json:"last_error,omitempty"`
}

// Sanitized returns u normalized for storage and output: an unrecognized
// state becomes unknown, the free-text fields are cut to MaxUpdateTextBytes,
// LastError survives only for a failed state, and LastCheckedAt survives only
// when it is a valid RFC 3339 time (re-emitted in UTC).
func (u UpdateStatus) Sanitized() UpdateStatus {
	switch u.State {
	case UpdateStateUpToDate, UpdateStatePending, UpdateStateFailed, UpdateStateDisabled, UpdateStateUnknown:
	default:
		u.State = UpdateStateUnknown
	}
	u.LatestVersion = truncateUTF8(u.LatestVersion, MaxUpdateTextBytes)
	u.LastError = truncateUTF8(u.LastError, MaxUpdateTextBytes)
	if u.State != UpdateStateFailed {
		u.LastError = ""
	}
	if t, err := time.Parse(time.RFC3339, u.LastCheckedAt); err == nil {
		u.LastCheckedAt = t.UTC().Format(time.RFC3339)
	} else {
		u.LastCheckedAt = ""
	}
	return u
}

// truncateUTF8 cuts s to at most max bytes without splitting a rune.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// UpdateStatusMessage is the frame of TypeUpdateStatus.
type UpdateStatusMessage struct {
	Type   string       `json:"type"`
	Update UpdateStatus `json:"update"`
}

// UpdateCheckResult is the result of update.check. Started is false when a
// check was already running or queued; its outcome shows up in the Agent's
// UpdateStatus either way.
type UpdateCheckResult struct {
	Started bool `json:"started"`
}

// HostOverviewResult is the result of host.overview. Every field except OS
// and Arch is omitted when the platform cannot provide it, never zero-filled,
// so a missing field and a real zero stay distinguishable.
type HostOverviewResult struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
	// OSName is a product family such as "Windows 11" or "Ubuntu"; OSVersion
	// is the version, which on Windows is the dotted version ending in the
	// build number and on Linux the os-release VERSION_ID.
	OSName    string `json:"os_name,omitempty"`
	OSVersion string `json:"os_version,omitempty"`
	Hostname  string `json:"hostname,omitempty"`
	// UptimeSeconds is a pointer so that an uptime of 0 is not omitted.
	UptimeSeconds *uint64          `json:"uptime_seconds,omitempty"`
	LoadAverage   *HostLoadAverage `json:"load_average,omitempty"`
	Memory        *HostMemory      `json:"memory,omitempty"`
	Disks         []HostDisk       `json:"disks,omitempty"`
	// DisksIncomplete is true when a mount did not answer in time and is
	// missing from Disks.
	DisksIncomplete bool `json:"disks_incomplete,omitempty"`
	// Docker and Tmux report whether the executables are currently on the
	// Agent's PATH (Tmux is never true on Windows).
	Docker *bool `json:"docker,omitempty"`
	Tmux   *bool `json:"tmux,omitempty"`
}

// HostLoadAverage is the 1, 5 and 15 minute load average.
type HostLoadAverage struct {
	One     float64 `json:"one"`
	Five    float64 `json:"five"`
	Fifteen float64 `json:"fifteen"`
}

// HostMemory is physical memory in bytes.
type HostMemory struct {
	TotalBytes     uint64 `json:"total_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
}

// HostDisk is one local volume. Path is the drive root on Windows (`C:\`)
// and the mount point on Linux. FSType is omitted when the platform does not
// report it. FreeBytes is the space available to the Agent's user, which a
// quota can make smaller than the volume's free space.
type HostDisk struct {
	Path       string `json:"path"`
	FSType     string `json:"fs_type,omitempty"`
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
}

// ProcessSnapshotParams selects and bounds a process.snapshot. Empty Sort
// means "pid" and zero Limit means the default; the Agent validates both.
type ProcessSnapshotParams struct {
	Filter string `json:"filter,omitempty"`
	Sort   string `json:"sort,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// ProcessSnapshotResult is the result of process.snapshot. MatchedCount is
// the number of visible processes that passed the filter, before the limit;
// UnreadableCount counts visible processes whose command line could not be
// read, before the filter.
type ProcessSnapshotResult struct {
	Processes       []ProcessInfo `json:"processes"`
	MatchedCount    int           `json:"matched_count"`
	Truncated       bool          `json:"truncated"`
	UnreadableCount int           `json:"unreadable_count"`
}

// ProcessInfo is one process. Every field except PID, PPID and Name is
// omitted when the platform cannot provide it, never zero-filled.
type ProcessInfo struct {
	PID  int    `json:"pid"`
	PPID int    `json:"ppid"`
	Name string `json:"name"`
	User string `json:"user,omitempty"`
	// Command is the command line cut to a fixed length; CommandTruncated
	// reports the cut.
	Command          string `json:"command,omitempty"`
	CommandTruncated bool   `json:"command_truncated,omitempty"`
	// CPUSeconds is cumulative user plus system time; CPUPercent is that
	// divided by ElapsedSeconds (a lifetime average, like ps %cpu).
	CPUSeconds     *float64 `json:"cpu_seconds,omitempty"`
	CPUPercent     *float64 `json:"cpu_percent,omitempty"`
	RSSBytes       *uint64  `json:"rss_bytes,omitempty"`
	ElapsedSeconds *uint64  `json:"elapsed_seconds,omitempty"`
}

// Hello is the first message an Agent sends after connecting.
type Hello struct {
	Type         string       `json:"type"`
	DeviceID     string       `json:"device_id"`
	DeviceSecret string       `json:"device_secret"`
	AgentVersion string       `json:"agent_version"`
	OS           string       `json:"os"`
	Arch         string       `json:"arch"`
	Capabilities Capabilities `json:"capabilities"`
	// Update is nil for Agents that predate auto-update reporting.
	Update *UpdateStatus `json:"update,omitempty"`
	// Probes is nil for Agents that predate probe reporting or have nothing
	// to measure.
	Probes *Probes `json:"probes,omitempty"`
}

// Request is a single RPC call multiplexed on the Agent<->Gateway
// WebSocket connection.
type Request struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
}

// NewRequest marshals params and returns a Request with Type set;
// callers must still assign a unique RequestID before sending it.
func NewRequest(method string, params any) (*Request, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return &Request{Type: TypeRequest, Method: method, Params: raw}, nil
}

// RPCError is the "error" field of a failed Response.
// It implements the error interface so Gateway-side callers can return
// it directly.
type RPCError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return e.Code + ": " + e.Message }

// Response is the reply to a Request, correlated by RequestID.
type Response struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *RPCError       `json:"error,omitempty"`
}
