package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"time"

	"command-relay-mcp/internal/backend"
	"command-relay-mcp/internal/proto"
)

// CommandExecParams is the payload of command.exec / command.read.
type CommandExecParams struct {
	Command         string            `json:"command"`
	Cwd             string            `json:"cwd,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	TimeoutMs       int               `json:"timeout_ms,omitempty"`
	ClientContextID string            `json:"client_context_id,omitempty"`
	ClientSubject   string            `json:"client_subject,omitempty"`
	// Async is honored by command.exec only: the call returns right after
	// the process starts and TimeoutMs does not apply. command.read rejects it.
	Async bool `json:"async,omitempty"`
	// KillOnTimeout is required by command.exec (and process.start) and
	// rejected by command.read. It is a pointer so an absent or null value
	// can be told apart from false. With true, a synchronous call whose wait
	// ends by timeout or cancellation ends the whole process tree; with
	// false the process keeps running. It has no effect on async starts.
	KillOnTimeout *bool `json:"kill_on_timeout"`
}

const killOnTimeoutRequiredMessage = "kill_on_timeout is required: send true to end the process tree on timeout, or false to leave it running"

// requireKillOnTimeout is the one place that enforces the required argument
// for every call that starts an execution.
func requireKillOnTimeout(p *bool) (bool, *proto.RPCError) {
	if p == nil {
		return false, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: killOnTimeoutRequiredMessage}
	}
	return *p, nil
}

// killOnTimeoutGraceMs is how long a graceful stop may take before the tree
// is killed; the caller's reply waits for it.
const killOnTimeoutGraceMs = 1000

// CommandExecResult covers both response shapes: timed_out=false and
// timed_out=true use the same struct.
type CommandExecResult struct {
	ExecutionID string `json:"execution_id,omitempty"`
	ProcessID   string `json:"process_id"`
	OSPID       int    `json:"os_pid"`
	Stdout      string `json:"stdout"`
	Stderr      string `json:"stderr"`
	ExitCode    *int   `json:"exit_code"`
	TimedOut    bool   `json:"timed_out"`
	// SandboxViolation is set only by command.read: a non-zero exit from
	// a command that ran inside the read-only sandbox means the sandbox
	// denied a mutation attempt exactly as intended, which is still an
	// RPC success. This flag is how the caller tells that apart from
	// any other non-zero exit. Always false for command.exec, which
	// never runs sandboxed.
	SandboxViolation bool `json:"sandbox_violation,omitempty"`
	// StdoutTruncated/StderrTruncated are set when the corresponding
	// stream exceeded proto.MaxCommandOutputBytes and was cut off in
	// this response — command.exec/command.read are one-shot with no
	// paging, so this is the caller's only signal that output beyond
	// the cap was discarded.
	StdoutTruncated bool `json:"stdout_truncated,omitempty"`
	StderrTruncated bool `json:"stderr_truncated,omitempty"`
	// TreeTerminated is set when kill_on_timeout ended the process tree;
	// TerminatedProcesses is how many processes were alive then, omitted when
	// the platform could not tell.
	TreeTerminated      bool `json:"tree_terminated,omitempty"`
	TerminatedProcesses *int `json:"terminated_processes,omitempty"`
	// StdoutDroppedBytes/StderrDroppedBytes count only the bytes the ring
	// buffer evicted, which can no longer be recovered by any later read.
	StdoutDroppedBytes int64 `json:"stdout_dropped_bytes,omitempty"`
	StderrDroppedBytes int64 `json:"stderr_dropped_bytes,omitempty"`
	// Async marks a start that returned before the process exited; the
	// retention fields tell the caller how long its output and history row
	// stay readable. They are set for async starts only.
	Async                   bool  `json:"async,omitempty"`
	OutputRetentionSeconds  int64 `json:"output_retention_seconds,omitempty"`
	HistoryRetentionSeconds int64 `json:"history_retention_seconds,omitempty"`
	// HistoryError is set instead of ExecutionID when the history row could
	// not be written at start: execution_get cannot resolve it, so an async
	// caller must poll process_read by ProcessID, and a synchronous result
	// already carries the command's output. A synchronous call whose end
	// could not be recorded keeps ExecutionID and also sets HistoryError:
	// the row exists but may show as unfinished.
	HistoryError string `json:"history_error,omitempty"`
}

const asyncHistoryErrorMessage = "history write failed; execution_id is not available, use process_read with process_id"

const syncHistoryEndErrorMessage = "history write failed; the end of this execution was not recorded, execution_get may show it as unfinished"

const (
	defaultExecTimeoutMs = 30_000
	// maxExecTimeoutMs caps caller-supplied timeout_ms so a single slow
	// command.exec/command.read call can't hold its per-request handler
	// goroutine open indefinitely and delay Connection's reconnect.
	maxExecTimeoutMs = 300_000
)

type CommandHandlers struct {
	mgr              *Manager
	sandboxMgr       *Manager // nil if the sandbox is unavailable on this Agent
	hist             *HistoryStore
	deviceID         string
	defaultTimeoutMs int
}

func NewCommandHandlers(mgr, sandboxMgr *Manager, hist *HistoryStore, deviceID string, defaultTimeoutMs int) *CommandHandlers {
	if defaultTimeoutMs <= 0 {
		defaultTimeoutMs = defaultExecTimeoutMs
	}
	return &CommandHandlers{mgr: mgr, sandboxMgr: sandboxMgr, hist: hist, deviceID: deviceID, defaultTimeoutMs: defaultTimeoutMs}
}

// clampTimeoutMs resolves a caller-supplied timeout_ms (0 meaning "use
// the default") to an effective value no larger than maxExecTimeoutMs,
// so an excessive caller-supplied timeout can't be honored unbounded.
func clampTimeoutMs(requested, fallback int) int {
	timeoutMs := requested
	if timeoutMs <= 0 {
		timeoutMs = fallback
	}
	if timeoutMs > maxExecTimeoutMs {
		timeoutMs = maxExecTimeoutMs
	}
	return timeoutMs
}

func newExecutionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Exec implements command.exec: normal, state-changing execution.
func (h *CommandHandlers) Exec(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p CommandExecParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	killOnTimeout, rpcErr := requireKillOnTimeout(p.KillOnTimeout)
	if rpcErr != nil {
		return nil, rpcErr
	}
	timeoutMs := clampTimeoutMs(p.TimeoutMs, h.defaultTimeoutMs)

	rec, err := h.mgr.Start(backend.StartOptions{Command: p.Command, Cwd: p.Cwd, Env: p.Env})
	if err != nil {
		log.Printf("agent: process-management failure: command_exec start failed: %v", err)
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}

	execID := newExecutionID()
	waitCtx := context.Background()
	if !p.Async {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
		defer cancel()
	}
	historyErr := h.hist.RecordStart(waitCtx, ExecutionStart{
		ExecutionID: execID, ProcessID: rec.ID, DeviceID: h.deviceID,
		Mode: "write", Command: p.Command, Cwd: p.Cwd, StartedAt: rec.StartedAt,
		ClientContextID: p.ClientContextID, ClientSubject: p.ClientSubject,
	})
	if historyErr != nil {
		log.Printf("agent: history RecordStart failed for execution %s: %v", execID, historyErr)
	}

	if p.Async {
		res := CommandExecResult{
			ProcessID: rec.ID, OSPID: rec.OSPID, Async: true,
			OutputRetentionSeconds:  int64(h.mgr.FinishedTTL() / time.Second),
			HistoryRetentionSeconds: int64(h.hist.Retention() / time.Second),
		}
		if historyErr != nil {
			res.HistoryError = asyncHistoryErrorMessage
			return res, nil
		}
		h.recordEndEventually(execID, rec)
		res.ExecutionID = execID
		return res, nil
	}

	exitCode, timedOut := rec.Wait(waitCtx)
	var terminated *int
	treeTerminated := false
	if timedOut && killOnTimeout {
		if alive := h.endTreeOnTimeout(rec); alive != 0 {
			treeTerminated = true
			if alive > 0 {
				terminated = &alive
			}
		}
	}
	resultExecID, historyError := h.finishSyncHistory(execID, rec, historyErr, timedOut, exitCode)

	stdout, stdoutTruncated, stdoutDropped := readCapturedOutput(rec.Stdout)
	stderr, stderrTruncated, stderrDropped := readCapturedOutput(rec.Stderr)
	return CommandExecResult{
		ExecutionID: resultExecID, HistoryError: historyError, ProcessID: rec.ID, OSPID: rec.OSPID,
		Stdout: string(stdout), Stderr: string(stderr),
		ExitCode: exitCode, TimedOut: timedOut,
		TreeTerminated: treeTerminated, TerminatedProcesses: terminated,
		StdoutTruncated:    stdoutTruncated,
		StderrTruncated:    stderrTruncated,
		StdoutDroppedBytes: stdoutDropped,
		StderrDroppedBytes: stderrDropped,
	}, nil
}

// endTreeOnTimeout ends the whole process tree of a call that timed out (or
// was cancelled) and records it. It returns the tree size when termination
// started: 0 when nothing was left or the termination failed, -1 when the
// size was unknown.
func (h *CommandHandlers) endTreeOnTimeout(rec *ProcessRecord) int {
	alive, err := h.mgr.Terminate(rec.ID, killOnTimeoutGraceMs)
	if err != nil {
		log.Printf("agent: process-management failure: ending the tree of timed-out process %s (pid %d) failed: %v", rec.ID, rec.OSPID, err)
		return 0
	}
	log.Printf("agent: process %s (pid %d) tree terminated after timeout, processes alive before: %d", rec.ID, rec.OSPID, alive)
	if err := h.hist.RecordTermination(rec.ID, alive); err != nil {
		log.Printf("agent: history RecordTermination failed for process %s: %v", rec.ID, err)
	}
	return alive
}

// endTime is the completion instant to persist for rec: the one recorded
// when it exited, so history and the live process state agree.
func endTime(rec *ProcessRecord) time.Time {
	if t := rec.FinishedAt(); !t.IsZero() {
		return t
	}
	return time.Now()
}

// readCapturedOutput returns the stream's output capped at
// proto.MaxCommandOutputBytes. truncated is true when bytes were lost at
// either end: dropped from the head by the ring buffer, or left unread
// after the cap. dropped counts only the bytes evicted from the head.
func readCapturedOutput(rb *RingBuffer) (data []byte, truncated bool, dropped int64) {
	data, next, dropped := rb.ReadFrom(0, proto.MaxCommandOutputBytes)
	return data, dropped > 0 || next < rb.Len(), dropped
}

// finishSyncHistory completes the history row of a synchronous call and
// returns the execution_id and history_error to put in its result. A failed
// start yields no execution_id, since it would not resolve; a failed end
// keeps it, because the row exists but stays unfinished. A timed-out call
// has already replied by the time its end is recorded, so that failure can
// only be logged.
func (h *CommandHandlers) finishSyncHistory(execID string, rec *ProcessRecord, startErr error, timedOut bool, exitCode *int) (resultExecID, historyError string) {
	if startErr != nil {
		return "", asyncHistoryErrorMessage
	}
	if timedOut {
		h.recordEndEventually(execID, rec)
		return execID, ""
	}
	if err := h.hist.RecordEnd(execID, endTime(rec), exitCode); err != nil {
		log.Printf("agent: history RecordEnd failed for execution %s: %v", execID, err)
		return execID, syncHistoryEndErrorMessage
	}
	return execID, ""
}

// recordEndEventually completes execID's history row once its process
// actually finishes, for the timeout case where Exec/Read return to the
// caller before that happens. A timeout leaves the process running unless
// kill_on_timeout ended its tree, and either way its real, fully-observable
// outcome would otherwise sit in execution_get/execution_list as
// ended_at=NULL forever. That's unlike
// exit_code=NULL, which is reserved for a genuinely unobservable
// outcome (e.g. Agent crash) — this exit *was* observed, just not by
// this call.
func (h *CommandHandlers) recordEndEventually(execID string, rec *ProcessRecord) {
	go func() {
		exitCode, _ := rec.Wait(context.Background())
		if err := h.hist.RecordEnd(execID, endTime(rec), exitCode); err != nil {
			log.Printf("agent: history RecordEnd failed for execution %s: %v", execID, err)
		}
	}()
}

// Read implements command.read. Returns unsupported rather than
// silently running normally when the sandbox backend is unavailable —
// never falls back to a plain command.exec.
func (h *CommandHandlers) Read(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p CommandExecParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	if p.Async {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "async is not supported by command.read"}
	}
	if p.KillOnTimeout != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "kill_on_timeout is not supported by command.read"}
	}
	if h.sandboxMgr == nil {
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "command_read sandbox not available on this Agent"}
	}
	timeoutMs := clampTimeoutMs(p.TimeoutMs, h.defaultTimeoutMs)

	rec, err := h.sandboxMgr.Start(backend.StartOptions{Command: p.Command, Cwd: p.Cwd, Env: p.Env})
	if errors.Is(err, backend.ErrSandboxSetup) {
		log.Printf("agent: sandbox failure: command_read setup failed: %v", err)
		return nil, &proto.RPCError{Code: proto.ErrSandboxViolation, Message: "sandbox setup failed for this call"}
	}
	if err != nil {
		log.Printf("agent: process-management failure: command_read start failed: %v", err)
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}

	execID := newExecutionID()
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	historyErr := h.hist.RecordStart(waitCtx, ExecutionStart{
		ExecutionID: execID, ProcessID: rec.ID, DeviceID: h.deviceID,
		Mode: "read", Command: p.Command, Cwd: p.Cwd, StartedAt: rec.StartedAt,
		ClientContextID: p.ClientContextID, ClientSubject: p.ClientSubject,
	})
	if historyErr != nil {
		log.Printf("agent: history RecordStart failed for execution %s: %v", execID, historyErr)
	}

	exitCode, timedOut := rec.Wait(waitCtx)
	resultExecID, historyError := h.finishSyncHistory(execID, rec, historyErr, timedOut, exitCode)

	// The sandbox setup itself failing is a distinct condition from the
	// sandboxed command's own non-zero exit (which is a normal RPC success
	// — the sandbox worked as intended): always sandbox_violation, never a
	// plain exit code. Detected via the backend's out-of-band status pipe
	// (ProcessRecord.SandboxSetupFailed), not the exit code itself — that
	// reserved code is also an ordinary exit code the sandboxed command
	// could legitimately return on its own.
	if !timedOut && rec.SandboxSetupFailed() {
		log.Printf("agent: sandbox failure for execution %s: command_read setup failed", execID)
		return nil, &proto.RPCError{Code: proto.ErrSandboxViolation, Message: "sandbox setup failed for this call"}
	}

	stdout, stdoutTruncated, stdoutDropped := readCapturedOutput(rec.Stdout)
	stderr, stderrTruncated, stderrDropped := readCapturedOutput(rec.Stderr)
	return CommandExecResult{
		ExecutionID: resultExecID, HistoryError: historyError, ProcessID: rec.ID, OSPID: rec.OSPID,
		Stdout: string(stdout), Stderr: string(stderr),
		ExitCode: exitCode, TimedOut: timedOut,
		// A non-zero exit under this sandboxed run means the sandbox
		// denied a mutation attempt exactly as intended — never true on
		// timeout, since there is no exit code yet.
		SandboxViolation:   !timedOut && exitCode != nil && *exitCode != 0,
		StdoutTruncated:    stdoutTruncated,
		StderrTruncated:    stderrTruncated,
		StdoutDroppedBytes: stdoutDropped,
		StderrDroppedBytes: stderrDropped,
	}, nil
}
