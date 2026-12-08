package gateway

import (
	"encoding/json"
	"sync"
	"testing"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type hostProcessesRecorder struct {
	mu     sync.Mutex
	params []agent.HostProcessesParams
}

func (r *hostProcessesRecorder) reply(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
	if req.Method != proto.MethodHostProcesses {
		return nil, nil, false
	}
	var p agent.HostProcessesParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}, true
	}
	r.mu.Lock()
	r.params = append(r.params, p)
	r.mu.Unlock()
	return json.RawMessage(`{"processes":[{"pid":42,"parent_pid":4,"name":"` + deviceID + `.exe","threads":3,"working_set_bytes":1,"private_bytes":2,"cpu_user_ms":3,"cpu_kernel_ms":4}],"total_matched":7,"truncated":true}`), nil, true
}

func TestHostProcesses_ForwardsParamsAndRelaysResult(t *testing.T) {
	e := newBatchEnv(t)
	rec := &hostProcessesRecorder{}
	e.addDevice("win", rec.reply)

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "host_processes", Arguments: map[string]any{"device_id": "win", "name": "vrchat", "limit": 5}})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: %v, %+v", err, res)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	var out agent.HostProcessesResult
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.TotalMatched != 7 || !out.Truncated || len(out.Processes) != 1 || out.Processes[0].PID != 42 || out.Processes[0].Name != "win.exe" {
		t.Fatalf("result = %+v", out)
	}
	if want := (agent.HostProcessesParams{Name: "vrchat", Limit: 5}); len(rec.params) != 1 || rec.params[0] != want {
		t.Fatalf("forwarded params = %+v, want [%+v]", rec.params, want)
	}
}

func TestHostProcesses_OfflineDevice(t *testing.T) {
	e := newBatchEnv(t)
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "host_processes", Arguments: map[string]any{"device_id": "ghost"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if got, want := errorText(t, res), `device_offline: device "ghost" is offline`; got != want {
		t.Fatalf("error = %q, want %q", got, want)
	}
}

func TestHostProcesses_IsReadOnlyAndBatchFansOut(t *testing.T) {
	e := newBatchEnv(t)
	rec := &hostProcessesRecorder{}
	e.addDevice("a", rec.reply)
	e.addDevice("b", rec.reply)

	tools, err := e.session.ListTools(e.ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var found bool
	for _, tool := range tools.Tools {
		if tool.Name == "host_processes" {
			found = true
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatalf("host_processes must be read-only: %+v", tool.Annotations)
			}
		}
	}
	if !found {
		t.Fatal("host_processes is not listed")
	}

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"tool": "host_processes", "device_ids": []string{"a", "b"}, "arguments": map[string]any{"name": "x"}},
	}})
	if res.IsError || len(out.Results) != 2 || out.Results[0].Status != "ok" || out.Results[1].Status != "ok" {
		t.Fatalf("batch = %+v (error=%v)", out, res.IsError)
	}
}
