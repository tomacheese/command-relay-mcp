package proto

import "encoding/json"

// Message types identify the kind of JSON payload sent over the wire.
const (
	TypeHello    = "hello"
	TypeRequest  = "request"
	TypeResponse = "response"
)

// Method names identify the RPC being invoked, e.g. "process.read".
const (
	MethodDevicePing       = "device.ping"
	MethodCommandExec      = "command.exec"
	MethodCommandRead      = "command.read"
	MethodReadQuery        = "read.query"
	MethodProcessStart     = "process.start"
	MethodProcessRead      = "process.read"
	MethodProcessWrite     = "process.write"
	MethodProcessWait      = "process.wait"
	MethodProcessTerminate = "process.terminate"
	MethodProcessList      = "process.list"
	MethodExecutionList    = "execution.list"
	MethodExecutionGet     = "execution.get"
	MethodFileRead         = "file.read"
	MethodFileStat         = "file.stat"
	MethodFileList         = "file.list"
	MethodFileWrite        = "file.write"
	MethodFileUpload       = "file.upload"
	MethodFileMove         = "file.move"
	MethodFileDelete       = "file.delete"
	MethodDirectoryCreate  = "directory.create"
	MethodTmuxSend         = "tmux.send"
	MethodTmuxNewSession   = "tmux.new_session"
	MethodTmuxKillSession  = "tmux.kill_session"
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
	MethodFileMove:         true,
	MethodFileDelete:       true,
	MethodDirectoryCreate:  true,
	MethodTmuxSend:         true,
	MethodTmuxNewSession:   true,
	MethodTmuxKillSession:  true,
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
