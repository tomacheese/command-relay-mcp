package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"command-relay-mcp/internal/proto"
)

// ExecutionListParams is the payload of execution.list.
type ExecutionListParams struct {
	Limit int `json:"limit,omitempty"`
}

type ExecutionListResult struct {
	Executions []Execution `json:"executions"`
}

// ExecutionGetParams is the payload of execution.get. The output fields
// apply only when IncludeOutput is set, and follow process.read's offset
// model.
type ExecutionGetParams struct {
	ExecutionID   string `json:"execution_id"`
	IncludeOutput bool   `json:"include_output,omitempty"`
	StdoutOffset  int64  `json:"stdout_offset,omitempty"`
	StderrOffset  int64  `json:"stderr_offset,omitempty"`
	MaxBytes      int    `json:"max_bytes,omitempty"`
}

type ExecutionGetResult struct {
	Execution Execution         `json:"execution"`
	Process   *ExecutionProcess `json:"process,omitempty"`
}

// Values of ExecutionProcess.State.
const (
	processStateRunning     = "running"
	processStateExited      = "exited"
	processStateUnavailable = "unavailable"
)

// ExecutionProcess is the live runtime view of an execution's process.
// State "unavailable" means the runtime record is gone (discarded after
// the finished-process TTL, or the Agent restarted), so no output can be
// read. A caller has the whole output exactly when State is "exited" and
// HasMoreOutput is false.
type ExecutionProcess struct {
	State              string `json:"state"`
	ExitCode           *int   `json:"exit_code"`
	Stdout             string `json:"stdout"`
	Stderr             string `json:"stderr"`
	NextStdoutOffset   int64  `json:"next_stdout_offset"`
	NextStderrOffset   int64  `json:"next_stderr_offset"`
	StdoutDroppedBytes int64  `json:"stdout_dropped_bytes"`
	StderrDroppedBytes int64  `json:"stderr_dropped_bytes"`
	HasMoreOutput      bool   `json:"has_more_output"`
	// OutputComplete is true only when the process has exited, nothing
	// remains to read, and no byte of either stream was ever evicted from
	// the Agent's buffer, so the output read from offset 0 is the whole
	// output. It stays false after any eviction even if this poll's own
	// dropped-byte counts are zero.
	OutputComplete bool `json:"output_complete"`

	OutputRetentionSeconds  int64 `json:"output_retention_seconds,omitempty"`
	HistoryRetentionSeconds int64 `json:"history_retention_seconds,omitempty"`
}

const defaultExecutionListLimit = 100

type ExecutionHandlers struct {
	mgr        *Manager
	sandboxMgr *Manager // nil if the sandbox is unavailable on this Agent
	hist       *HistoryStore
}

func NewExecutionHandlers(mgr, sandboxMgr *Manager, hist *HistoryStore) *ExecutionHandlers {
	return &ExecutionHandlers{mgr: mgr, sandboxMgr: sandboxMgr, hist: hist}
}

// List implements execution.list: history only, never live process
// state.
func (h *ExecutionHandlers) List(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p ExecutionListParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	limit := p.Limit
	if limit <= 0 {
		limit = defaultExecutionListLimit
	}
	list, err := h.hist.List(limit)
	if err != nil {
		log.Printf("agent: history List failed: %v", err)
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	return ExecutionListResult{Executions: list}, nil
}

// Get implements execution.get.
func (h *ExecutionHandlers) Get(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p ExecutionGetParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	if p.StdoutOffset < 0 {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("stdout_offset must be >= 0, got %d", p.StdoutOffset)}
	}
	if p.StderrOffset < 0 {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("stderr_offset must be >= 0, got %d", p.StderrOffset)}
	}
	exec, err := h.hist.Get(p.ExecutionID)
	if err == sql.ErrNoRows {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "execution_id not found: " + p.ExecutionID}
	}
	if err != nil {
		log.Printf("agent: history Get failed for execution %s: %v", p.ExecutionID, err)
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	if exec.EndedAt == nil {
		deriveEndFromProcess(exec, h.mgr, h.sandboxMgr)
	}
	result := ExecutionGetResult{Execution: *exec}
	if p.IncludeOutput {
		result.Process = h.readProcess(exec.ProcessID, p)
	}
	return result, nil
}

// deriveEndFromProcess fills in the end of an execution whose history row
// has not been completed yet although its process already exited, so the
// row is not left without an end time. The stored row is untouched.
func deriveEndFromProcess(exec *Execution, mgr, sandboxMgr *Manager) {
	rec, _, ok := findProcess(mgr, sandboxMgr, exec.ProcessID)
	if !ok || !rec.Exited() {
		return
	}
	finished := rec.FinishedAt()
	exec.EndedAt = &finished
	if exec.ExitCode == nil {
		exec.ExitCode = rec.ExitCode()
	}
}

func (h *ExecutionHandlers) readProcess(processID string, p ExecutionGetParams) *ExecutionProcess {
	out := &ExecutionProcess{
		State:                   processStateUnavailable,
		NextStdoutOffset:        p.StdoutOffset,
		NextStderrOffset:        p.StderrOffset,
		OutputRetentionSeconds:  int64(h.mgr.FinishedTTL() / time.Second),
		HistoryRetentionSeconds: int64(h.hist.Retention() / time.Second),
	}
	rec, owner, ok := findProcess(h.mgr, h.sandboxMgr, processID)
	if !ok {
		return out
	}
	out.OutputRetentionSeconds = int64(owner.FinishedTTL() / time.Second)

	// Exited must be sampled before the buffers are read: once it is true
	// the buffers are final, so HasMoreOutput below is accurate.
	out.State = processStateRunning
	if rec.Exited() {
		out.State = processStateExited
	}
	out.ExitCode = rec.ExitCode()

	maxBytes := clampMaxBytes(p.MaxBytes)
	final := out.State == processStateExited
	stdout, nextOut, droppedOut := rec.Stdout.ReadFromRunes(p.StdoutOffset, maxBytes, final)
	stderr, nextErr, droppedErr := rec.Stderr.ReadFromRunes(p.StderrOffset, maxBytes, final)
	out.Stdout, out.Stderr = string(stdout), string(stderr)
	out.NextStdoutOffset, out.NextStderrOffset = nextOut, nextErr
	out.StdoutDroppedBytes, out.StderrDroppedBytes = droppedOut, droppedErr
	out.HasMoreOutput = nextOut < rec.Stdout.Len() || nextErr < rec.Stderr.Len()
	out.OutputComplete = final && !out.HasMoreOutput && rec.Stdout.Dropped() == 0 && rec.Stderr.Dropped() == 0
	return out
}
