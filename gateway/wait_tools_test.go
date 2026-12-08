package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	endedExecutionJSON   = `{"execution":{"ExecutionID":"e1","ProcessID":"p1","EndedAt":"2026-01-01T00:00:00Z"}}`
	runningExecutionJSON = `{"execution":{"ExecutionID":"e1","ProcessID":"p1"}}`
)

func rawJSON(s string) json.RawMessage { return json.RawMessage(s) }

func callWaitTool(t *testing.T, e *batchEnv, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	return res
}

func decodeExecutionWait(t *testing.T, res *mcp.CallToolResult) ExecutionWaitResult {
	t.Helper()
	if res.IsError {
		t.Fatalf("execution_wait returned a tool error: %+v", res.Content)
	}
	var out ExecutionWaitResult
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	return out
}

func decodeTmuxWait(t *testing.T, res *mcp.CallToolResult) TmuxWaitResult {
	t.Helper()
	if res.IsError {
		t.Fatalf("tmux_wait returned a tool error: %+v", res.Content)
	}
	var out TmuxWaitResult
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	return out
}

func toolErrorText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if !res.IsError || len(res.Content) != 1 {
		t.Fatalf("want one tool error content, got IsError=%v content=%+v", res.IsError, res.Content)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("error content is %T, want *mcp.TextContent", res.Content[0])
	}
	return text.Text
}

func TestClampWaitTimeout(t *testing.T) {
	for _, tc := range []struct {
		ms   int
		want time.Duration
	}{
		{1, time.Millisecond},
		{30_000, 30 * time.Second},
		{50_000, 50 * time.Second},
		{50_001, 50 * time.Second},
		{10_000_000, 50 * time.Second},
	} {
		got, err := clampWaitTimeout(tc.ms)
		if err != nil || got != tc.want {
			t.Errorf("clampWaitTimeout(%d) = %v, %v; want %v", tc.ms, got, err, tc.want)
		}
	}
	for _, ms := range []int{0, -1} {
		if _, err := clampWaitTimeout(ms); err == nil {
			t.Errorf("clampWaitTimeout(%d) succeeded, want an error", ms)
		}
	}
}

func TestWaitTools_AdvertiseRequiredTimeoutAndCap(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range tools.Tools {
		byName[tool.Name] = tool
	}
	for _, name := range []string{"execution_wait", "tmux_wait"} {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("tool %s is not registered", name)
		}
		schemaJSON, _ := json.Marshal(tool.InputSchema)
		var schema struct {
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(schemaJSON, &schema); err != nil {
			t.Fatalf("unmarshal %s schema: %v", name, err)
		}
		found := false
		for _, r := range schema.Required {
			found = found || r == "timeout_ms"
		}
		if !found {
			t.Errorf("%s required = %v, want timeout_ms among them", name, schema.Required)
		}
		for _, phrase := range []string{"50 seconds", "not an error"} {
			if !strings.Contains(tool.Description, phrase) {
				t.Errorf("%s description lacks %q", name, phrase)
			}
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not marked read-only", name)
		}
	}
}

func TestExecutionWait_FinishedRowReturnsWithoutProcessWait(t *testing.T) {
	e := newBatchEnv(t)
	d := e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return rawJSON(endedExecutionJSON), nil, req.Method == proto.MethodExecutionGet
	})

	out := decodeExecutionWait(t, callWaitTool(t, e, "execution_wait", map[string]any{"device_id": "pine", "execution_id": "e1", "timeout_ms": 20000}))
	if !out.Finished || out.TimedOut || out.Execution.ExecutionID != "e1" || out.Execution.EndedAt == nil {
		t.Fatalf("result = %+v, want finished e1", out)
	}
	if n := d.callCount(proto.MethodProcessWait); n != 0 {
		t.Fatalf("process.wait calls = %d, want 0", n)
	}
}

func TestExecutionWait_ReturnsWhenProcessExitsBeforeTimeout(t *testing.T) {
	e := newBatchEnv(t)
	var exited atomic.Bool
	d := e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		switch req.Method {
		case proto.MethodExecutionGet:
			if exited.Load() {
				return rawJSON(endedExecutionJSON), nil, true
			}
			return rawJSON(runningExecutionJSON), nil, true
		case proto.MethodProcessWait:
			time.Sleep(100 * time.Millisecond)
			exited.Store(true)
			return rawJSON(`{"exit_code":0,"timed_out":false}`), nil, true
		}
		return nil, nil, false
	})

	out := decodeExecutionWait(t, callWaitTool(t, e, "execution_wait", map[string]any{"device_id": "pine", "execution_id": "e1", "timeout_ms": 20000}))
	if !out.Finished || out.TimedOut {
		t.Fatalf("result = %+v, want finished and not timed out", out)
	}
	if out.WaitedMs < 100 || out.WaitedMs > 5000 {
		t.Fatalf("waited_ms = %d, want between 100 and 5000", out.WaitedMs)
	}
	if n := d.callCount(proto.MethodProcessWait); n != 1 {
		t.Fatalf("process.wait calls = %d, want 1", n)
	}
}

func TestExecutionWait_TimeoutIsANormalResultAndNeverTerminates(t *testing.T) {
	e := newBatchEnv(t)
	d := e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		switch req.Method {
		case proto.MethodExecutionGet:
			return rawJSON(runningExecutionJSON), nil, true
		case proto.MethodProcessWait:
			return rawJSON(`{"exit_code":null,"timed_out":true}`), nil, true
		}
		return nil, nil, false
	})

	out := decodeExecutionWait(t, callWaitTool(t, e, "execution_wait", map[string]any{"device_id": "pine", "execution_id": "e1", "timeout_ms": 200}))
	if out.Finished || !out.TimedOut || out.Execution.ExecutionID != "e1" || out.Execution.EndedAt != nil {
		t.Fatalf("result = %+v, want a running e1 that timed out", out)
	}
	if n := d.callCount(proto.MethodProcessTerminate); n != 0 {
		t.Fatalf("process.terminate calls = %d, want 0", n)
	}
}

func TestExecutionWait_ProcessNotHeldReturnsImmediately(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		switch req.Method {
		case proto.MethodExecutionGet:
			return rawJSON(runningExecutionJSON), nil, true
		case proto.MethodProcessWait:
			return nil, &proto.RPCError{Code: proto.ErrProcessNotFound, Message: "process_id not found: p1"}, true
		}
		return nil, nil, false
	})

	out := decodeExecutionWait(t, callWaitTool(t, e, "execution_wait", map[string]any{"device_id": "pine", "execution_id": "e1", "timeout_ms": 20000}))
	if out.Finished || out.TimedOut {
		t.Fatalf("result = %+v, want neither finished nor timed out", out)
	}
	if out.WaitedMs > 5000 {
		t.Fatalf("waited_ms = %d, want far below the 20000 ms timeout", out.WaitedMs)
	}
}

func TestExecutionWait_RejectsBadTimeout(t *testing.T) {
	e := newBatchEnv(t)
	d := e.addDevice("pine", echoReply)

	res := callWaitTool(t, e, "execution_wait", map[string]any{"device_id": "pine", "execution_id": "e1", "timeout_ms": 0})
	if got, want := toolErrorText(t, res), "invalid_request: timeout_ms must be at least 1, got 0"; got != want {
		t.Fatalf("zero timeout error = %q, want %q", got, want)
	}
	res = callWaitTool(t, e, "execution_wait", map[string]any{"device_id": "pine", "execution_id": "e1"})
	if !res.IsError {
		t.Fatal("a missing timeout_ms was accepted")
	}
	if n := d.callCount(proto.MethodExecutionGet); n != 0 {
		t.Fatalf("execution.get calls = %d, want 0 for a rejected request", n)
	}
}

func TestBatchCall_RunsWaitTools(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		switch req.Method {
		case proto.MethodExecutionGet:
			return rawJSON(endedExecutionJSON), nil, true
		case proto.MethodReadQuery:
			return captureReply("build ok"), nil, true
		}
		return nil, nil, false
	})

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"id": "exec", "tool": "execution_wait", "arguments": map[string]any{"device_id": "pine", "execution_id": "e1", "timeout_ms": 1000}},
		map[string]any{"id": "tmux", "tool": "tmux_wait", "arguments": map[string]any{"device_id": "pine", "pane_id": "%3", "pattern": "build ok", "timeout_ms": 1000}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 2 {
		t.Fatalf("results = %+v, want 2", out.Results)
	}
	for _, item := range out.Results {
		if item.Status != "ok" {
			t.Fatalf("result %+v, want status ok", item)
		}
	}
	var execResult ExecutionWaitResult
	if err := unmarshalStructured(out.Results[0].Result, &execResult); err != nil || !execResult.Finished {
		t.Fatalf("execution_wait result = %+v (err %v), want finished", out.Results[0].Result, err)
	}
	var tmuxResult TmuxWaitResult
	if err := unmarshalStructured(out.Results[1].Result, &tmuxResult); err != nil || !tmuxResult.Matched {
		t.Fatalf("tmux_wait result = %+v (err %v), want matched", out.Results[1].Result, err)
	}
}

func shortenTmuxWaitPoll(t *testing.T) {
	t.Helper()
	old := tmuxWaitPollInterval
	tmuxWaitPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { tmuxWaitPollInterval = old })
}

func captureReply(stdout string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"stdout": stdout, "exit_code": 0})
	return raw
}

func TestTmuxWait_MatchesImmediately(t *testing.T) {
	shortenTmuxWaitPoll(t)
	e := newBatchEnv(t)
	d := e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return captureReply("build ok\n$ "), nil, req.Method == proto.MethodReadQuery
	})

	out := decodeTmuxWait(t, callWaitTool(t, e, "tmux_wait", map[string]any{"device_id": "pine", "pane_id": "%3", "pattern": "build ok", "timeout_ms": 20000}))
	if !out.Matched || out.TimedOut || out.Capture.Stdout != "build ok\n$ " {
		t.Fatalf("result = %+v, want a match", out)
	}
	if n := d.callCount(proto.MethodReadQuery); n != 1 {
		t.Fatalf("read.query calls = %d, want 1", n)
	}
}

func TestTmuxWait_MatchesAfterALaterPoll(t *testing.T) {
	shortenTmuxWaitPoll(t)
	e := newBatchEnv(t)
	var calls atomic.Int32
	d := e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		if req.Method != proto.MethodReadQuery {
			return nil, nil, false
		}
		if calls.Add(1) < 4 {
			return captureReply("still running\n"), nil, true
		}
		return captureReply("still running\nDONE\n"), nil, true
	})

	out := decodeTmuxWait(t, callWaitTool(t, e, "tmux_wait", map[string]any{"device_id": "pine", "pane_id": "%3", "pattern": "DONE", "timeout_ms": 20000}))
	if !out.Matched || out.TimedOut {
		t.Fatalf("result = %+v, want a match", out)
	}
	if n := d.callCount(proto.MethodReadQuery); n != 4 {
		t.Fatalf("read.query calls = %d, want 4", n)
	}
	if out.WaitedMs > 5000 {
		t.Fatalf("waited_ms = %d, want far below the 20000 ms timeout", out.WaitedMs)
	}
}

func TestTmuxWait_TimeoutReturnsLatestCapture(t *testing.T) {
	shortenTmuxWaitPoll(t)
	e := newBatchEnv(t)
	var calls atomic.Int32
	e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		if req.Method != proto.MethodReadQuery {
			return nil, nil, false
		}
		return captureReply("capture " + string(rune('a'+calls.Add(1)%26))), nil, true
	})

	out := decodeTmuxWait(t, callWaitTool(t, e, "tmux_wait", map[string]any{"device_id": "pine", "pane_id": "%3", "pattern": "never", "timeout_ms": 150}))
	if out.Matched || !out.TimedOut {
		t.Fatalf("result = %+v, want a timeout", out)
	}
	want := "capture " + string(rune('a'+calls.Load()%26))
	if out.Capture.Stdout != want {
		t.Fatalf("capture = %q, want the latest capture %q", out.Capture.Stdout, want)
	}
}

func TestTmuxWait_FailedCaptureReturnsAtOnce(t *testing.T) {
	shortenTmuxWaitPoll(t)
	for name, reply := range map[string]string{
		"non-zero exit": `{"stdout":"","stderr":"can't find pane: %9","exit_code":1}`,
		"no exit code":  `{"stdout":"never"}`,
		"agent timeout": `{"stdout":"never","exit_code":0,"timed_out":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newBatchEnv(t)
			d := e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
				return rawJSON(reply), nil, req.Method == proto.MethodReadQuery
			})

			out := decodeTmuxWait(t, callWaitTool(t, e, "tmux_wait", map[string]any{"device_id": "pine", "pane_id": "%9", "pattern": "never", "timeout_ms": 20000}))
			if out.Matched || out.TimedOut {
				t.Fatalf("result = %+v, want neither matched nor timed out", out)
			}
			if n := d.callCount(proto.MethodReadQuery); n != 1 {
				t.Fatalf("read.query calls = %d, want 1", n)
			}
		})
	}
}

func TestTmuxWait_RejectsBadArguments(t *testing.T) {
	e := newBatchEnv(t)
	d := e.addDevice("pine", echoReply)

	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"empty pattern":    {map[string]any{"pattern": "", "timeout_ms": 1000}, "invalid_request: pattern must be 1 to 1024 bytes, got 0"},
		"long pattern":     {map[string]any{"pattern": strings.Repeat("x", 1025), "timeout_ms": 1000}, "invalid_request: pattern must be 1 to 1024 bytes, got 1025"},
		"zero timeout":     {map[string]any{"pattern": "x", "timeout_ms": 0}, "invalid_request: timeout_ms must be at least 1, got 0"},
		"negative timeout": {map[string]any{"pattern": "x", "timeout_ms": -5}, "invalid_request: timeout_ms must be at least 1, got -5"},
	} {
		t.Run(name, func(t *testing.T) {
			args := map[string]any{"device_id": "pine", "pane_id": "%3"}
			for k, v := range tc.args {
				args[k] = v
			}
			if got := toolErrorText(t, callWaitTool(t, e, "tmux_wait", args)); got != tc.want {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
		})
	}
	if n := d.callCount(proto.MethodReadQuery); n != 0 {
		t.Fatalf("read.query calls = %d, want 0 for rejected requests", n)
	}
}

func TestTmuxWait_CancelledContextStopsPolling(t *testing.T) {
	shortenTmuxWaitPoll(t)
	e := newBatchEnv(t)
	d := e.addDevice("pine", func(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return captureReply("nothing"), nil, req.Method == proto.MethodReadQuery
	})

	ctx, cancel := context.WithCancel(e.ctx)
	done := make(chan error, 1)
	go func() {
		_, err := tmuxWait(ctx, e.reg, TmuxWaitToolParams{DeviceID: "pine", PaneID: "%3", Pattern: "never", TimeoutMs: 20000})
		done <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); d.callCount(proto.MethodReadQuery) < 3; {
		if time.Now().After(deadline) {
			t.Fatal("tmux_wait never polled the Agent three times")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the cancelled wait returned no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled wait did not return")
	}

	time.Sleep(200 * time.Millisecond)
	settled := d.callCount(proto.MethodReadQuery)
	time.Sleep(200 * time.Millisecond)
	if got := d.callCount(proto.MethodReadQuery); got != settled {
		t.Fatalf("read.query calls grew from %d to %d after cancellation", settled, got)
	}
}
