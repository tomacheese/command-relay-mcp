package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"command-relay-mcp/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// --- devices_list / device_ping ---

type DeviceSummary struct {
	DeviceID string `json:"device_id"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	// Connected is false for a device that connected before but is offline now.
	Connected bool `json:"connected"`
	// LastSeenAt is an RFC3339 UTC time, set only when Connected is false.
	LastSeenAt   string             `json:"last_seen_at,omitempty"`
	AgentVersion string             `json:"agent_version,omitempty"`
	Capabilities DeviceCapabilities `json:"capabilities"`
	Update       UpdateSummary      `json:"update"`
	// VersionSkew is true only for a connected device whose Agent version
	// differs from the Gateway's; it is omitted otherwise.
	VersionSkew bool `json:"version_skew,omitempty"`
}

// UpdateSummary is a device's auto-update status. State is "unknown" for an
// Agent that never reported one.
type UpdateSummary struct {
	State         string `json:"state"`
	LatestVersion string `json:"latest_version,omitempty"`
	// LastCheckedAt is an RFC3339 UTC time.
	LastCheckedAt string `json:"last_checked_at,omitempty"`
	// LastError is set only when State is "failed".
	LastError string `json:"last_error,omitempty"`
}

type DeviceCapabilities struct {
	Sandbox SandboxCapability `json:"sandbox"`
	// Docker and Tmux are omitted when the Agent did not report them.
	Docker *bool `json:"docker,omitempty"`
	Tmux   *bool `json:"tmux,omitempty"`
	// Tools is omitted when the Agent did not report it.
	Tools map[string]proto.ToolSupport `json:"tools,omitempty"`
	// Probes is omitted when the Agent reported none.
	Probes *proto.Probes `json:"probes,omitempty"`
}

type SandboxCapability struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
}

// versionSkewed reports whether an Agent version differs from the Gateway's.
// An unreleased Gateway build or an Agent that reports no version is not
// comparable. One leading "v" is ignored because the Gateway's version
// string may carry it while the Agent's does not.
func versionSkewed(gatewayVersion, agentVersion string) bool {
	if agentVersion == "" || gatewayVersion == version.DevVersion {
		return false
	}
	return strings.TrimPrefix(agentVersion, "v") != strings.TrimPrefix(gatewayVersion, "v")
}

func summarizeDevice(d DeviceInfo, gatewayVersion string) DeviceSummary {
	s := DeviceSummary{
		DeviceID: d.DeviceID, OS: d.OS, Arch: d.Arch, Connected: d.Connected, AgentVersion: d.AgentVersion,
		VersionSkew: d.Connected && versionSkewed(gatewayVersion, d.AgentVersion),
		Capabilities: DeviceCapabilities{
			Sandbox: SandboxCapability{Supported: d.Capabilities.CommandRead},
			Docker:  d.Capabilities.Docker,
			Tmux:    d.Capabilities.Tmux,
			Tools:   d.Capabilities.Tools,
			Probes:  d.Probes,
		},
	}
	if !d.Capabilities.CommandRead {
		s.Capabilities.Sandbox.Reason = d.Capabilities.SandboxUnavailableReason
	}
	s.Update = UpdateSummary{State: proto.UpdateStateUnknown}
	if d.Update != nil {
		s.Update = UpdateSummary{State: d.Update.State, LatestVersion: d.Update.LatestVersion, LastCheckedAt: d.Update.LastCheckedAt, LastError: d.Update.LastError}
	}
	if !d.Connected {
		s.LastSeenAt = d.LastSeenAt.UTC().Format(time.RFC3339)
	}
	return s
}

// GatewaySummary is the Gateway's own state, so a version skew with its
// Agents is visible from the MCP surface.
type GatewaySummary struct {
	Version string `json:"version"`
	// StartedAt is an RFC3339 UTC time.
	StartedAt        string `json:"started_at"`
	UptimeSeconds    int64  `json:"uptime_seconds"`
	ConnectedDevices int    `json:"connected_devices"`
	KnownDevices     int    `json:"known_devices"`
}

type DevicesListResult struct {
	Gateway GatewaySummary  `json:"gateway"`
	Devices []DeviceSummary `json:"devices"`
}

type DeviceIDParams struct {
	DeviceID string `json:"device_id"`
}

// deviceCall resolves device_id to its AgentConn, or returns a
// device_offline tool error if it is not registered. It also logs MCP
// tool invocation metadata and routing failures — never the
// params/result payload itself, which may carry command output.
func deviceCall(ctx context.Context, reg *Registry, deviceID, method string, params any) (json.RawMessage, error) {
	conn, ok := reg.Get(deviceID)
	if !ok {
		log.Printf("gateway: routing failure: device %q is offline for %s", deviceID, method)
		return nil, &proto.RPCError{Code: proto.ErrDeviceOffline, Message: fmt.Sprintf("device %q is offline", deviceID)}
	}
	log.Printf("gateway: invoking %s on device %q", method, deviceID)
	return conn.Call(ctx, method, params)
}

// NewMCPServer registers every tool group against the given
// Registry. Every tool is registered unconditionally
// regardless of any device's advertised capabilities
// (proto.Capabilities): an unsupported capability is reported entirely
// by the Agent's own per-call capability check (e.g.
// CommandHandlers.Read returning ErrUnsupported when sandboxMgr is
// nil), not by the Gateway declining to register or route the tool.
func NewMCPServer(reg *Registry, opts ...ServerOption) *mcp.Server {
	var o serverOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.audit == nil {
		o.audit = &AuditLog{}
	}

	// batch_call dispatches to a second server without the audit middleware
	// and without batch_call: a client cannot name itself out of the audit,
	// and batch_call writes one record per expanded call itself.
	dispatch := newToolServer(reg)
	server := newToolServer(reg)
	registerBatchTool(server, dispatch, reg, o.audit)
	server.AddReceivingMiddleware(auditMiddleware(o.audit))
	return server
}

// ServerOption configures NewMCPServer.
type ServerOption func(*serverOptions)

type serverOptions struct {
	audit *AuditLog
}

// WithAuditLog sets where tool-call audit records go. Without it they go to
// the standard log.
func WithAuditLog(a *AuditLog) ServerOption {
	return func(o *serverOptions) { o.audit = a }
}

// newToolServer registers every tool except batch_call.
func newToolServer(reg *Registry) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "command-relay-mcp", Version: version.Version}, nil)

	mcp.AddTool(server, &mcp.Tool{Name: "devices_list", Description: "List every device the Gateway has seen, including ones that are offline now (connected=false, with last_seen_at). Each entry shows the Agent version and capabilities: sandbox (command_read support and why not), docker and tmux (omitted when the Agent did not report them), and tools: per-tool supported and reason for the tools whose support depends on the device (a tool not listed there has no known device-specific restriction; tools is omitted when the Agent did not report it). It also shows the Agent's auto-update status in update: state (up_to_date, pending, failed, disabled, or unknown for an Agent that does not report it), latest_version, last_checked_at, and last_error when state is failed. It also shows capabilities.probes, what the Agent measured on the machine itself (at start and about every 5 minutes; devices_list never runs a probe): sudo on Linux (available, unavailable or unknown: whether passwordless sudo works for the Agent's user), interactive_session on Windows (none, console, logon_screen, remote or unknown) and screen_capture_scope on Windows (none, normal, secure_only, normal_and_secure or unknown: what screen_capture can capture right now) and elevated_input on Windows (available, unavailable or unknown: whether elevated GUI input, the elevated argument of window_focus, keyboard_send and mouse_click, can be delivered now through the optional elevated input component). Each probe has value, an optional reason and measured_at; unknown means the measurement was inconclusive and is never reported as available. A probe that does not apply to the OS, or from an Agent that does not report probes, is omitted. Capabilities, probes and update status of an offline device come from its last connection and may be stale. The result also has a gateway object with the Gateway's own version, started_at, uptime_seconds, connected_devices and known_devices. A connected device whose Agent version differs from the Gateway version has version_skew=true (omitted otherwise, and never reported by a development Gateway)."},
		func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, DevicesListResult, error) {
			out := DevicesListResult{Devices: []DeviceSummary{}}
			for _, d := range reg.List() {
				out.Devices = append(out.Devices, summarizeDevice(d, version.Version))
				if d.Connected {
					out.Gateway.ConnectedDevices++
				}
			}
			out.Gateway.KnownDevices = len(out.Devices)
			out.Gateway.Version = version.Version
			out.Gateway.StartedAt = reg.StartedAt().UTC().Format(time.RFC3339)
			out.Gateway.UptimeSeconds = max(0, int64(reg.now().Sub(reg.StartedAt()).Seconds()))
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "device_ping", Description: "Check that a specific device is reachable.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDParams) (*mcp.CallToolResult, agent.PingResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodDevicePing, struct{}{})
			if err != nil {
				return nil, agent.PingResult{}, err
			}
			var out agent.PingResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.PingResult{}, err
			}
			return nil, out, nil
		})

	registerCommandTools(server, reg)
	registerProcessTools(server, reg)
	registerHostProcessTools(server, reg)
	registerExecutionTools(server, reg)
	registerFilesystemTools(server, reg)
	registerSearchTools(server, reg)
	registerReadQueryTools(server, reg)
	registerTmuxTools(server, reg)
	registerWaitTools(server, reg)
	registerUpdateTools(server, reg)
	registerHostTools(server, reg)
	registerProcessSnapshotTool(server, reg)
	registerScreenCaptureTool(server, reg)
	registerGUIInputTools(server, reg)
	registerNetworkTools(server, reg)

	return server
}

// NewMCPHTTPHandlerNoAuth is a deliberate, temporary rollback: OAuth and
// bearer-token verification were both removed to unblock a client whose
// connector setup failed against them. Re-add a verifier before this
// runs on anything but a trusted network.
func NewMCPHTTPHandlerNoAuth(reg *Registry, serverOpts ...ServerOption) http.Handler {
	server := NewMCPServer(reg, serverOpts...)
	// JSONResponse: without this, every /mcp response streams as SSE,
	// and ChatGPT's tunnel-client discovery probe treats that as invalid.
	//
	// This applies to every tool call, not only discovery. The Gateway's
	// tools already return one final result instead of streaming
	// interim progress, so no client-visible behavior is lost.
	//
	// Stateless: a non-stateless server can't advertise the 2026-07-28
	// protocol in server/discover, so ChatGPT's discover-first client
	// commits to the modern per-request flow and gets every following
	// call rejected with 400. This also drops Mcp-Session-Id management
	// entirely — see CommandExecToolParams.ClientContextID.
	opts := &mcp.StreamableHTTPOptions{JSONResponse: true, Stateless: true}
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server { return server }, opts)
}

// NewMCPMux mounts the MCP handler only at /mcp, so a probe to an
// unrelated path (e.g. OAuth discovery) gets a plain 404 instead of
// the handler's own 400 — some clients misread that as a discovery
// failure.
func NewMCPMux(reg *Registry, opts ...ServerOption) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/mcp", NewMCPHTTPHandlerNoAuth(reg, opts...))
	return mux
}

// --- command_exec / command_read ---

type CommandExecToolParams struct {
	DeviceID  string            `json:"device_id"`
	Command   string            `json:"command"`
	Cwd       string            `json:"cwd,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	TimeoutMs int               `json:"timeout_ms,omitempty"`
	// ClientContextID is opaque and caller-chosen: MCP Stateless mode
	// (see NewMCPHTTPHandlerNoAuth) manages no session to derive it from,
	// so only the client knows which calls belong together.
	ClientContextID string `json:"client_context_id,omitempty"`
	Async           bool   `json:"async,omitempty"`
	// KillOnTimeout is required (see agent.CommandExecParams.KillOnTimeout):
	// the missing omitempty makes the generated schema list it as required,
	// and the pointer lets the Agent tell an explicit false from an absent
	// value.
	KillOnTimeout *bool `json:"kill_on_timeout"`
}

// CommandReadToolParams is command_read's input. It is a separate type
// from CommandExecToolParams so the tool's schema does not advertise async,
// which command_read rejects.
type CommandReadToolParams struct {
	DeviceID        string            `json:"device_id"`
	Command         string            `json:"command"`
	Cwd             string            `json:"cwd,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	TimeoutMs       int               `json:"timeout_ms,omitempty"`
	ClientContextID string            `json:"client_context_id,omitempty"`
}

func withClientSubject(req *mcp.CallToolRequest, out agent.CommandExecParams) agent.CommandExecParams {
	if req.Extra != nil && req.Extra.TokenInfo != nil {
		out.ClientSubject = req.Extra.TokenInfo.UserID
	}
	return out
}

func (p CommandExecToolParams) toAgentParams(req *mcp.CallToolRequest) agent.CommandExecParams {
	return withClientSubject(req, agent.CommandExecParams{Command: p.Command, Cwd: p.Cwd, Env: p.Env, TimeoutMs: p.TimeoutMs, ClientContextID: p.ClientContextID, Async: p.Async, KillOnTimeout: p.KillOnTimeout})
}

func (p CommandReadToolParams) toAgentParams(req *mcp.CallToolRequest) agent.CommandExecParams {
	return withClientSubject(req, agent.CommandExecParams{Command: p.Command, Cwd: p.Cwd, Env: p.Env, TimeoutMs: p.TimeoutMs, ClientContextID: p.ClientContextID})
}

func registerCommandTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{Name: "command_exec", Description: "Run a shell command with normal Agent privileges. Can change host state. " +
		"kill_on_timeout is required (true or false; a call without it is rejected with invalid_request). " +
		"By default the call waits up to timeout_ms for the command to finish. " +
		"With kill_on_timeout true, when that wait ends by timeout the Agent ends the whole process tree (process group on Linux, Job Object on Windows) before replying, and the result reports tree_terminated and terminated_processes. " +
		"With false the process keeps running after a timeout and can be followed with process_read, process_wait and execution_get, and ended with process_terminate. " +
		"Choose true for work that is safe to cut off (reads, queries, one-shot scripts, rerunnable builds). " +
		"Choose false for work that must be allowed to keep running or finish on its own: executions left running on purpose (for example nohup ... & with a polled log), and executions that would break or be left half-done if forcibly ended, such as writes, updates, migrations, backups and installs. " +
		"With async:true there is no timeout, so the value has no effect there. A process that leaves the process group on Linux (for example via setsid) is not reached by true. " +
		"With async:true it returns immediately with process_id and execution_id (timeout_ms is ignored): " +
		"poll execution_get with include_output:true, passing back next_stdout_offset/next_stderr_offset, " +
		"until process.output_complete is true. " +
		"If the result has history_error instead of execution_id, execution_get cannot find the execution: use process_read with process_id " +
		"(the process is still running when async, and a synchronous call has already run and its output is in the result). " +
		"If it has both execution_id and history_error, the end of a synchronous call was not recorded and execution_get may show it as unfinished."},
		func(ctx context.Context, req *mcp.CallToolRequest, in CommandExecToolParams) (*mcp.CallToolResult, agent.CommandExecResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodCommandExec, in.toAgentParams(req))
			if err != nil {
				return nil, agent.CommandExecResult{}, err
			}
			var out agent.CommandExecResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.CommandExecResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "command_read", Description: "Run a shell command inside a read-only sandbox. Returns unsupported if the target device's Agent has no working sandbox backend. " +
		"If the result has history_error instead of execution_id, the command already ran and its output is in the result, but execution_get cannot find the execution. " +
		"If it has both, the end was not recorded and execution_get may show the execution as unfinished.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in CommandReadToolParams) (*mcp.CallToolResult, agent.CommandExecResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodCommandRead, in.toAgentParams(req))
			if err != nil {
				return nil, agent.CommandExecResult{}, err
			}
			var out agent.CommandExecResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.CommandExecResult{}, err
			}
			return nil, out, nil
		})
}

// --- process_* ---

type ProcessStartToolParams struct {
	DeviceID string            `json:"device_id"`
	Command  string            `json:"command"`
	Cwd      string            `json:"cwd,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	// ClientContextID: see CommandExecToolParams.ClientContextID.
	ClientContextID string `json:"client_context_id,omitempty"`
	// KillOnTimeout is required; see CommandExecToolParams.KillOnTimeout.
	KillOnTimeout *bool `json:"kill_on_timeout"`
}

func processStartParams(req *mcp.CallToolRequest, in ProcessStartToolParams) agent.ProcessStartParams {
	out := agent.ProcessStartParams{Command: in.Command, Cwd: in.Cwd, Env: in.Env, ClientContextID: in.ClientContextID, KillOnTimeout: in.KillOnTimeout}
	if req.Extra != nil && req.Extra.TokenInfo != nil {
		out.ClientSubject = req.Extra.TokenInfo.UserID
	}
	return out
}

type ProcessReadToolParams struct {
	DeviceID     string `json:"device_id"`
	ProcessID    string `json:"process_id"`
	StdoutOffset int64  `json:"stdout_offset"`
	StderrOffset int64  `json:"stderr_offset"`
	MaxBytes     int    `json:"max_bytes,omitempty"`
}

type ProcessWriteToolParams struct {
	DeviceID  string `json:"device_id"`
	ProcessID string `json:"process_id"`
	Data      string `json:"data"`
}

type ProcessWaitToolParams struct {
	DeviceID  string `json:"device_id"`
	ProcessID string `json:"process_id"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

type ProcessTerminateToolParams struct {
	DeviceID  string `json:"device_id"`
	ProcessID string `json:"process_id"`
	GraceMs   int    `json:"grace_ms,omitempty"`
}

func registerProcessTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{Name: "process_start", Description: "Start a long-running process without waiting for it to finish. " +
		"kill_on_timeout is required (true or false; a call without it is rejected with invalid_request). A started process has no timeout, so the value has no effect here; state the intent with the same rule as command_exec: false for work that must keep running or finish on its own, including executions that would break or be left half-done if forcibly ended (writes, updates, migrations, backups), true for work that is safe to cut off. End a started process with process_terminate."},
		func(ctx context.Context, req *mcp.CallToolRequest, in ProcessStartToolParams) (*mcp.CallToolResult, agent.ProcessStartResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodProcessStart, processStartParams(req, in))
			if err != nil {
				return nil, agent.ProcessStartResult{}, err
			}
			var out agent.ProcessStartResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ProcessStartResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "process_read", Description: "Pull stdout/stderr from a tracked process, by byte offset.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in ProcessReadToolParams) (*mcp.CallToolResult, agent.ProcessReadResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodProcessRead, agent.ProcessReadParams{
				ProcessID: in.ProcessID, StdoutOffset: in.StdoutOffset, StderrOffset: in.StderrOffset, MaxBytes: in.MaxBytes,
			})
			if err != nil {
				return nil, agent.ProcessReadResult{}, err
			}
			var out agent.ProcessReadResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ProcessReadResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "process_write", Description: "Write UTF-8 text to a tracked process's stdin."},
		func(ctx context.Context, req *mcp.CallToolRequest, in ProcessWriteToolParams) (*mcp.CallToolResult, struct{}, error) {
			_, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodProcessWrite, agent.ProcessWriteParams{ProcessID: in.ProcessID, Data: in.Data})
			return nil, struct{}{}, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "process_wait", Description: "Wait for a tracked process to exit. A timeout never kills it.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in ProcessWaitToolParams) (*mcp.CallToolResult, agent.ProcessWaitResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodProcessWait, agent.ProcessWaitParams{ProcessID: in.ProcessID, TimeoutMs: in.TimeoutMs})
			if err != nil {
				return nil, agent.ProcessWaitResult{}, err
			}
			var out agent.ProcessWaitResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ProcessWaitResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "process_terminate", Description: "Terminate a tracked process's whole process tree."},
		func(ctx context.Context, req *mcp.CallToolRequest, in ProcessTerminateToolParams) (*mcp.CallToolResult, agent.ProcessTerminateResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodProcessTerminate, agent.ProcessTerminateParams{ProcessID: in.ProcessID, GraceMs: in.GraceMs})
			if err != nil {
				return nil, agent.ProcessTerminateResult{}, err
			}
			var out agent.ProcessTerminateResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ProcessTerminateResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "process_list", Description: "List processes tracked by a device's Agent.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDParams) (*mcp.CallToolResult, agent.ProcessListResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodProcessList, struct{}{})
			if err != nil {
				return nil, agent.ProcessListResult{}, err
			}
			var out agent.ProcessListResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ProcessListResult{}, err
			}
			return nil, out, nil
		})
}

// --- execution_list / execution_get ---

type ExecutionListToolParams struct {
	DeviceID string `json:"device_id"`
	Limit    int    `json:"limit,omitempty"`
}

type ExecutionGetToolParams struct {
	DeviceID    string `json:"device_id"`
	ExecutionID string `json:"execution_id"`
	// The remaining fields follow process_read's offset model and apply only
	// when IncludeOutput is true.
	IncludeOutput bool  `json:"include_output,omitempty"`
	StdoutOffset  int64 `json:"stdout_offset,omitempty"`
	StderrOffset  int64 `json:"stderr_offset,omitempty"`
	MaxBytes      int   `json:"max_bytes,omitempty"`
}

func registerExecutionTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{Name: "execution_list", Description: "List recent command/process executions recorded by a device's Agent history.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in ExecutionListToolParams) (*mcp.CallToolResult, agent.ExecutionListResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodExecutionList, agent.ExecutionListParams{Limit: in.Limit})
			if err != nil {
				return nil, agent.ExecutionListResult{}, err
			}
			var out agent.ExecutionListResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ExecutionListResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "execution_get", Description: "Get one recorded execution by execution_id. " +
		"With include_output:true the result also carries a process block with the live state (running, exited, or unavailable once the Agent no longer holds the process) " +
		"and stdout/stderr read from stdout_offset/stderr_offset (default 0), at most max_bytes each. " +
		"Pass next_stdout_offset/next_stderr_offset back to continue without re-reading bytes; stdout_dropped_bytes/stderr_dropped_bytes count bytes already evicted from the Agent's buffer. " +
		"A chunk does not end inside a UTF-8 character that is still arriving (unless max_bytes is smaller than one character), so next_*_offset can be a few bytes short of the chunk end. " +
		"The command is finished and its output is whole when process.output_complete is true (process.state is \"exited\", has_more_output is false, and no byte was ever evicted from the Agent's buffer); after any eviction it stays false. " +
		"output_retention_seconds is how long after exit the output stays readable and history_retention_seconds is how long after it finished the history row is kept.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in ExecutionGetToolParams) (*mcp.CallToolResult, agent.ExecutionGetResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodExecutionGet, agent.ExecutionGetParams{
				ExecutionID: in.ExecutionID, IncludeOutput: in.IncludeOutput,
				StdoutOffset: in.StdoutOffset, StderrOffset: in.StderrOffset, MaxBytes: in.MaxBytes,
			})
			if err != nil {
				return nil, agent.ExecutionGetResult{}, err
			}
			var out agent.ExecutionGetResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ExecutionGetResult{}, err
			}
			return nil, out, nil
		})
}

// --- file_* / directory_create ---

type FilePathToolParams struct {
	DeviceID string `json:"device_id"`
	Path     string `json:"path"`
}

type FileReadToolParams struct {
	DeviceID string `json:"device_id"`
	Path     string `json:"path"`
	Offset   *int64 `json:"offset,omitempty"`
	MaxBytes *int64 `json:"max_bytes,omitempty"`
	// Snapshot starts a snapshot at this read; SnapshotID continues one.
	Snapshot   bool   `json:"snapshot,omitempty"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

type FileUploadToolParams struct {
	DeviceID            string `json:"device_id"`
	Path                string `json:"path"`
	UploadID            string `json:"upload_id"`
	Offset              *int64 `json:"offset,omitempty"`
	ContentBase64       string `json:"content_base64,omitempty"`
	ExpectedChunkSHA256 string `json:"expected_chunk_sha256,omitempty"`
	Commit              bool   `json:"commit,omitempty"`
	ExpectedSHA256      string `json:"expected_sha256,omitempty"`
}

type FileDownloadToolParams struct {
	DeviceID   string `json:"device_id"`
	Path       string `json:"path"`
	DownloadID string `json:"download_id,omitempty"`
	Offset     *int64 `json:"offset,omitempty"`
	MaxBytes   *int64 `json:"max_bytes,omitempty"`
	Encoding   string `json:"encoding,omitempty"`
}

type DirectoryDownloadToolParams struct {
	DeviceID        string   `json:"device_id"`
	Path            string   `json:"path"`
	DownloadID      string   `json:"download_id,omitempty"`
	Offset          *int64   `json:"offset,omitempty"`
	MaxBytes        *int64   `json:"max_bytes,omitempty"`
	Encoding        string   `json:"encoding,omitempty"`
	Exclude         []string `json:"exclude,omitempty"`
	MaxArchiveBytes *int64   `json:"max_archive_bytes,omitempty"`
}

type ArchiveUploadToolParams struct {
	DeviceID            string `json:"device_id"`
	Destination         string `json:"destination"`
	UploadID            string `json:"upload_id"`
	Offset              *int64 `json:"offset,omitempty"`
	ContentBase64       string `json:"content_base64,omitempty"`
	ExpectedChunkSHA256 string `json:"expected_chunk_sha256,omitempty"`
	Commit              bool   `json:"commit,omitempty"`
	ExpectedSHA256      string `json:"expected_sha256,omitempty"`
}

type FileWriteToolParams struct {
	DeviceID       string `json:"device_id"`
	Path           string `json:"path"`
	ContentBase64  string `json:"content_base64"`
	Mode           string `json:"mode,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

type FileMoveToolParams struct {
	DeviceID string `json:"device_id"`
	From     string `json:"from"`
	To       string `json:"to"`
}

type DirectoryCreateToolParams struct {
	DeviceID  string `json:"device_id"`
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

func registerFilesystemTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{Name: "file_read", Description: "Read a file's content as base64. Optional offset and max_bytes (1 to 8388608) read a byte range; without max_bytes the rest of the file must fit in 8 MiB. size is the total file size and has_more reports whether bytes remain after the returned range. chunk_sha256 is the SHA-256 of the returned bytes. To pull a large file in chunks without racing a concurrent change, pass snapshot true on the first read and snapshot_id (from the result) with the next offset on each later read; the snapshot ends at the read that reaches the end of the file, which also returns the whole-file sha256. A change made in place fails with snapshot_changed and an idle or finished snapshot with snapshot_expired; start a new one then.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in FileReadToolParams) (*mcp.CallToolResult, agent.FileReadResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileRead, agent.FileReadParams{Path: in.Path, Offset: in.Offset, MaxBytes: in.MaxBytes, Snapshot: in.Snapshot, SnapshotID: in.SnapshotID})
			if err != nil {
				return nil, agent.FileReadResult{}, err
			}
			var out agent.FileReadResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.FileReadResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "file_stat", Description: "Get a file's size, mode, mtime, and whether it's a directory.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in FilePathToolParams) (*mcp.CallToolResult, agent.FileStatResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileStat, agent.FileStatParams{Path: in.Path})
			if err != nil {
				return nil, agent.FileStatResult{}, err
			}
			var out agent.FileStatResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.FileStatResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "file_list", Description: "List a directory's entries.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in FilePathToolParams) (*mcp.CallToolResult, agent.FileListResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileList, agent.FileListParams{Path: in.Path})
			if err != nil {
				return nil, agent.FileListResult{}, err
			}
			var out agent.FileListResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.FileListResult{}, err
			}
			return nil, out, nil
		})

	mcp.AddTool(server, &mcp.Tool{Name: "file_write", Description: "Write base64 content to a file. The default truncate mode replaces a regular file atomically through a temporary file in the same directory, so a failed write leaves the previous content, and needs write permission on that directory. Mode append writes in place. Optional expected_sha256 (hex digest of the decoded content, truncate mode only) fails with checksum_mismatch and leaves the target unchanged when the written content differs."},
		func(ctx context.Context, req *mcp.CallToolRequest, in FileWriteToolParams) (*mcp.CallToolResult, struct{}, error) {
			_, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileWrite, agent.FileWriteParams{Path: in.Path, ContentBase64: in.ContentBase64, Mode: in.Mode, ExpectedSHA256: in.ExpectedSHA256})
			return nil, struct{}{}, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "file_upload", Description: "Upload a large file in chunks of at most 2 MiB (decoded, sent as base64) that can be resumed. Choose a unique upload_id, then send each chunk with its offset (0 first, then the previous offset plus its length); the chunks build a hidden temporary file .<name>.upload-<upload_id> next to path, and the destination is untouched until a call with commit true replaces it atomically (the last chunk may carry commit, or commit may follow with an empty chunk). Optional expected_chunk_sha256 verifies a chunk, and expected_sha256 (commit only) verifies the whole file and fails with checksum_mismatch, leaving the destination unchanged. The result reports received (the next offset), chunk_sha256, and on commit the whole-file sha256. Re-sending an already applied chunk is harmless. To resume after a failure, call with only path and upload_id (no offset) to get received and the sha256 of the bytes received so far, then continue from there; verify that digest against your own prefix, and use a new upload_id if it differs. Upload files idle for 24 hours are removed by the next upload into the same directory. Only regular destination files are supported."},
		func(ctx context.Context, req *mcp.CallToolRequest, in FileUploadToolParams) (*mcp.CallToolResult, agent.FileUploadResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileUpload, agent.FileUploadParams{Path: in.Path, UploadID: in.UploadID, Offset: in.Offset, ContentBase64: in.ContentBase64, ExpectedChunkSHA256: in.ExpectedChunkSHA256, Commit: in.Commit, ExpectedSHA256: in.ExpectedSHA256})
			if err != nil {
				return nil, agent.FileUploadResult{}, err
			}
			var out agent.FileUploadResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.FileUploadResult{}, err
			}
			return nil, out, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "file_download", Description: "Download a large file in chunks of at most 2 MiB (decoded, sent as base64) that can be resumed, with a snapshot that makes a concurrent change fail instead of mixing versions. Start: call with only path (no download_id). The Agent pins the file and returns download_id, size, mtime and the whole-file sha256; this reads the whole file once to hash it, so it takes time proportional to the file size. Chunks: call with path, download_id and offset (0 first, then the previous offset plus its chunk.length); max_bytes (1 to 2097152, default 2097152) sets the chunk size. Each result has a chunk with offset, length, encoding, content_base64, chunk_sha256 and has_more. length and chunk_sha256 always describe the decoded bytes. Optional encoding gzip compresses the chunk before base64, which helps text and logs; always read chunk.encoding, because a chunk that does not get smaller is returned as identity. The chunk with has_more false ends the download and closes the snapshot; then compare the SHA-256 of the bytes you assembled with the sha256 from the start call. A chunk call can be repeated at any offset while the snapshot is open. If the file was modified in place the call fails with snapshot_changed (detected by size and mtime, so the final sha256 comparison is the authoritative check). After an interruption, repeat the chunk call; if it fails with snapshot_expired (idle for 5 minutes, Agent restart or already finished), start again and continue from your offset only when size, mtime and sha256 equal those of the first start, otherwise begin from offset 0. At most 16 snapshots (shared with file_read snapshot reads) are open per Agent. Only regular files are supported.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in FileDownloadToolParams) (*mcp.CallToolResult, agent.FileDownloadResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileDownload, agent.FileDownloadParams{Path: in.Path, DownloadID: in.DownloadID, Offset: in.Offset, MaxBytes: in.MaxBytes, Encoding: in.Encoding})
			if err != nil {
				return nil, agent.FileDownloadResult{}, err
			}
			var out agent.FileDownloadResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.FileDownloadResult{}, err
			}
			return nil, out, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "directory_download", Description: "Download a whole directory as one tar.gz archive in resumable chunks. " +
		"Start: call with path and max_archive_bytes (required, at least 1) and no download_id. The Agent packs the contents of the directory (not the directory itself) into a temporary tar.gz, pins it as a snapshot, and returns download_id, size, mtime and sha256 of the archive, plus entries (archived files and directories), skipped_symlinks and skipped_other. " +
		"Packing and hashing take time proportional to the tree size. max_archive_bytes caps the compressed archive: when it would be exceeded the call fails with archive_too_large and nothing is kept, never a truncated archive. " +
		"Optional exclude is a list of at most 64 base-name globs (path.Match syntax without / \\ { } !) matched against every entry name at any depth; a matching directory is skipped with everything below it. " +
		"Symlinks are not archived (counted in skipped_symlinks) and neither are devices, FIFOs and sockets (skipped_other). A file that changes while it is packed fails the call with snapshot_changed; start again. " +
		"Chunks: call with path, download_id and offset (0 first, then the previous offset plus chunk.length); max_bytes (1 to 2097152, default 2097152) and encoding (identity or gzip) work as in file_download, and the chunk with has_more false ends the download. entries, skipped_symlinks and skipped_other are only meaningful in the start result. " +
		"Compare the SHA-256 of the assembled bytes with sha256 from the start call, then save them as a .tar.gz or upload them to another device with archive_upload. " +
		"The temporary archive is deleted when the download ends, fails, or sits idle for 5 minutes (checked when the Agent next handles any snapshot call). snapshot_expired means start again. An open download uses one of the 16 snapshot slots per Agent, shared with file_read and file_download, and up to max_archive_bytes of temporary disk space. " +
		"An Agent that predates the tool fails with invalid_request: unknown method: directory.download.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in DirectoryDownloadToolParams) (*mcp.CallToolResult, agent.DirectoryDownloadResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodDirectoryDownload, agent.DirectoryDownloadParams{Path: in.Path, DownloadID: in.DownloadID, Offset: in.Offset, MaxBytes: in.MaxBytes, Encoding: in.Encoding, Exclude: in.Exclude, MaxArchiveBytes: in.MaxArchiveBytes})
			if err != nil {
				return nil, agent.DirectoryDownloadResult{}, err
			}
			var out agent.DirectoryDownloadResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.DirectoryDownloadResult{}, err
			}
			return nil, out, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "archive_upload", Description: "Upload a tar.gz archive in resumable chunks and extract it into a directory. " +
		"It works like file_upload (unique upload_id, chunks of at most 2 MiB decoded and base64 encoded at offset 0, then the previous offset plus its length, optional expected_chunk_sha256, a state query with only destination and upload_id, expected_sha256 on commit) with destination, the directory to create, in place of path. The chunks build a hidden temporary file .<name>.upload-<upload_id> next to destination. " +
		"destination must not exist or must be an empty directory (not a symlink), and its parent must exist; otherwise the call fails with invalid_request. " +
		"A call with commit true verifies the archive, extracts it into a hidden staging directory .<name>.extract-<upload_id> next to destination, and renames that directory to destination, so destination is either absent (or the empty directory it was) or complete, never partial. The result adds extracted with files, directories and bytes. " +
		"Only gzip-compressed tar with regular files and directories is accepted, such as the archive from directory_download. The whole extraction fails with invalid_request, naming the entry, and writes nothing outside the staging directory, when an entry name is absolute, contains .. or an empty element or a backslash (on Windows also a colon), when an entry is a symlink, hard link, device, FIFO or any other special type, when two entries collide, or when the archive exceeds the Agent's limits (200000 entries, 16 GiB of files, 20 GiB decompressed). " +
		"Ownership, timestamps and permission bits are not restored except the executable flag: files become 0644, or 0755 when the archive marks them executable, and directories 0755 (both subject to the Agent's umask). " +
		"After an extraction failure the uploaded archive is deleted, so start over with a new upload_id. A checksum_mismatch on commit, or a cancelled commit (timeout), keeps the uploaded archive so the commit can be retried. If the connection is lost during commit (execution_unknown), check destination with file_stat or file_list before retrying: a state query or repeated commit for a finished upload fails with invalid_request because destination is no longer empty. " +
		"Upload archives that were idle for 24 hours are removed by the next upload into the same directory. An Agent that predates the tool fails with invalid_request: unknown method: archive.upload."},
		func(ctx context.Context, req *mcp.CallToolRequest, in ArchiveUploadToolParams) (*mcp.CallToolResult, agent.ArchiveUploadResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodArchiveUpload, agent.ArchiveUploadParams{Destination: in.Destination, UploadID: in.UploadID, Offset: in.Offset, ContentBase64: in.ContentBase64, ExpectedChunkSHA256: in.ExpectedChunkSHA256, Commit: in.Commit, ExpectedSHA256: in.ExpectedSHA256})
			if err != nil {
				return nil, agent.ArchiveUploadResult{}, err
			}
			var out agent.ArchiveUploadResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.ArchiveUploadResult{}, err
			}
			return nil, out, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "file_move", Description: "Rename/move a file."},
		func(ctx context.Context, req *mcp.CallToolRequest, in FileMoveToolParams) (*mcp.CallToolResult, struct{}, error) {
			_, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileMove, agent.FileMoveParams{From: in.From, To: in.To})
			return nil, struct{}{}, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "file_delete", Description: "Delete a file."},
		func(ctx context.Context, req *mcp.CallToolRequest, in FilePathToolParams) (*mcp.CallToolResult, struct{}, error) {
			_, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodFileDelete, agent.FileDeleteParams{Path: in.Path})
			return nil, struct{}{}, err
		})

	mcp.AddTool(server, &mcp.Tool{Name: "directory_create", Description: "Create a directory. Non-recursive unless recursive:true."},
		func(ctx context.Context, req *mcp.CallToolRequest, in DirectoryCreateToolParams) (*mcp.CallToolResult, struct{}, error) {
			_, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodDirectoryCreate, agent.DirectoryCreateParams{Path: in.Path, Recursive: in.Recursive})
			return nil, struct{}{}, err
		})
}
