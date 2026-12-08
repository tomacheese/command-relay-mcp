package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// maxWaitTimeoutMs is the hard cap of one wait call, so that a wait
	// stays within what MCP clients and tunnels tolerate for a single call.
	maxWaitTimeoutMs = 50_000
	// maxWaitCallMarginMs is added to the remaining time for each Agent call,
	// so a wedged Agent cannot hold a wait past the cap plus this margin.
	maxWaitCallMarginMs = 2_000
	maxWaitPatternBytes = 1024
)

// tmuxWaitPollInterval is a variable so tests can shorten it.
var tmuxWaitPollInterval = 500 * time.Millisecond

// clampWaitTimeout rejects a missing or non-positive timeout_ms and caps a
// larger one at maxWaitTimeoutMs.
func clampWaitTimeout(ms int) (time.Duration, error) {
	if ms <= 0 {
		return 0, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("timeout_ms must be at least 1, got %d", ms)}
	}
	return time.Duration(min(ms, maxWaitTimeoutMs)) * time.Millisecond, nil
}

type waitClock struct {
	start time.Time
	limit time.Duration
}

func newWaitClock(limit time.Duration) waitClock { return waitClock{start: time.Now(), limit: limit} }

func (w waitClock) remaining() time.Duration { return w.limit - time.Since(w.start) }

func (w waitClock) elapsedMs() int64 { return time.Since(w.start).Milliseconds() }

func (w waitClock) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, max(w.remaining(), 0)+maxWaitCallMarginMs*time.Millisecond)
}

func (w waitClock) remainingMsCeil() int {
	return int(max((w.remaining()+time.Millisecond-1)/time.Millisecond, 1))
}

func isProcessNotFound(err error) bool {
	var rpcErr *proto.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrProcessNotFound
}

type ExecutionWaitToolParams struct {
	DeviceID    string `json:"device_id"`
	ExecutionID string `json:"execution_id"`
	TimeoutMs   int    `json:"timeout_ms"`
}

type ExecutionWaitResult struct {
	Execution agent.Execution `json:"execution"`
	Finished  bool            `json:"finished"`
	// TimedOut is true when the wait ran to its limit while the process was
	// still running. Neither Finished nor TimedOut means the Agent no longer
	// holds the process although the history row has no end.
	TimedOut bool  `json:"timed_out"`
	WaitedMs int64 `json:"waited_ms"`
}

type TmuxWaitToolParams struct {
	DeviceID  string `json:"device_id"`
	PaneID    string `json:"pane_id"`
	Pattern   string `json:"pattern"`
	TimeoutMs int    `json:"timeout_ms"`
	Lines     int    `json:"lines,omitempty"`
}

type TmuxWaitResult struct {
	Matched  bool                  `json:"matched"`
	TimedOut bool                  `json:"timed_out"`
	WaitedMs int64                 `json:"waited_ms"`
	Capture  agent.ReadQueryResult `json:"capture"`
}

func registerWaitTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "execution_wait",
		Description: "Wait inside one call until an execution finishes, instead of polling execution_get. " +
			"timeout_ms is required and capped at 50 seconds (50000); a larger value is lowered to the cap. " +
			"Returns as soon as the execution has ended: finished is true and execution carries exit_code and ended_at. " +
			"If the execution is still running at the limit the result has timed_out true and the current execution; that is a normal result, not an error, and the process keeps running (a wait never kills it). " +
			"If neither finished nor timed_out is true, the Agent no longer holds the process although the history row has no end. " +
			"The result does not carry output: read it with execution_get and include_output true.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ExecutionWaitToolParams) (*mcp.CallToolResult, ExecutionWaitResult, error) {
		out, err := executionWait(ctx, reg, in)
		return nil, out, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "tmux_wait",
		Description: "Wait inside one call until a plain substring pattern (1 to 1024 bytes) appears in a tmux pane, instead of polling tmux_capture. " +
			"The pattern is checked against the newest lines of the pane (lines, default 100, at most 500), including text already there, so it can match at once; a capture marked stdout_truncated can hide text. " +
			"timeout_ms is required and capped at 50 seconds (50000); a larger value is lowered to the cap. " +
			"Returns matched true with the capture as soon as the pattern is found. " +
			"At the limit it returns timed_out true with the latest capture; that is a normal result, not an error. " +
			"A failed capture, such as a missing pane or a capture that timed out on the Agent, returns at once with matched and timed_out both false and the capture's own exit_code, stderr and timed_out.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in TmuxWaitToolParams) (*mcp.CallToolResult, TmuxWaitResult, error) {
		out, err := tmuxWait(ctx, reg, in)
		return nil, out, err
	})
}

func executionWait(ctx context.Context, reg *Registry, in ExecutionWaitToolParams) (ExecutionWaitResult, error) {
	limit, err := clampWaitTimeout(in.TimeoutMs)
	if err != nil {
		return ExecutionWaitResult{}, err
	}
	clock := newWaitClock(limit)

	getExecution := func() (agent.Execution, error) {
		callCtx, cancel := clock.callContext(ctx)
		defer cancel()
		raw, err := deviceCall(callCtx, reg, in.DeviceID, proto.MethodExecutionGet, agent.ExecutionGetParams{ExecutionID: in.ExecutionID})
		if err != nil {
			return agent.Execution{}, err
		}
		var got agent.ExecutionGetResult
		if err := json.Unmarshal(raw, &got); err != nil {
			return agent.Execution{}, err
		}
		return got.Execution, nil
	}

	exec, err := getExecution()
	if err != nil {
		return ExecutionWaitResult{}, err
	}
	if exec.EndedAt != nil {
		return ExecutionWaitResult{Execution: exec, Finished: true, WaitedMs: clock.elapsedMs()}, nil
	}

	waitTimedOut := false
	if exec.ProcessID != "" {
		callCtx, cancel := clock.callContext(ctx)
		raw, err := deviceCall(callCtx, reg, in.DeviceID, proto.MethodProcessWait, agent.ProcessWaitParams{ProcessID: exec.ProcessID, TimeoutMs: clock.remainingMsCeil()})
		cancel()
		switch {
		case err == nil:
			var waited agent.ProcessWaitResult
			if err := json.Unmarshal(raw, &waited); err != nil {
				return ExecutionWaitResult{}, err
			}
			waitTimedOut = waited.TimedOut
		case !isProcessNotFound(err):
			return ExecutionWaitResult{}, err
		}
	}

	exec, err = getExecution()
	if err != nil {
		return ExecutionWaitResult{}, err
	}
	finished := exec.EndedAt != nil
	return ExecutionWaitResult{Execution: exec, Finished: finished, TimedOut: waitTimedOut && !finished, WaitedMs: clock.elapsedMs()}, nil
}

func tmuxWait(ctx context.Context, reg *Registry, in TmuxWaitToolParams) (TmuxWaitResult, error) {
	if n := len(in.Pattern); n < 1 || n > maxWaitPatternBytes {
		return TmuxWaitResult{}, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("pattern must be 1 to %d bytes, got %d", maxWaitPatternBytes, n)}
	}
	limit, err := clampWaitTimeout(in.TimeoutMs)
	if err != nil {
		return TmuxWaitResult{}, err
	}
	clock := newWaitClock(limit)
	params := agent.ReadQueryParams{Operation: "tmux_capture", PaneID: in.PaneID, Lines: in.Lines}

	for {
		callCtx, cancel := clock.callContext(ctx)
		raw, err := deviceCall(callCtx, reg, in.DeviceID, proto.MethodReadQuery, params)
		cancel()
		if err != nil {
			return TmuxWaitResult{}, err
		}
		var capture agent.ReadQueryResult
		if err := json.Unmarshal(raw, &capture); err != nil {
			return TmuxWaitResult{}, err
		}
		result := TmuxWaitResult{Capture: capture, WaitedMs: clock.elapsedMs()}

		switch {
		case capture.ExitCode == nil || *capture.ExitCode != 0 || capture.TimedOut:
			return result, nil
		case strings.Contains(capture.Stdout, in.Pattern):
			result.Matched = true
			return result, nil
		case clock.remaining() <= 0:
			result.TimedOut = true
			return result, nil
		}

		timer := time.NewTimer(min(tmuxWaitPollInterval, clock.remaining()))
		select {
		case <-ctx.Done():
			timer.Stop()
			return TmuxWaitResult{}, ctx.Err()
		case <-timer.C:
		}
	}
}
