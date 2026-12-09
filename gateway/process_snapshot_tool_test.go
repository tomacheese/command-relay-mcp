package gateway

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func processSnapshotFixture() proto.ProcessSnapshotResult {
	rss, elapsed := uint64(4096), uint64(60)
	cpu := 1.5
	return proto.ProcessSnapshotResult{
		Processes:       []proto.ProcessInfo{{PID: 7, PPID: 1, Name: "sleep", User: "root", Command: "sleep 60", CPUSeconds: &cpu, RSSBytes: &rss, ElapsedSeconds: &elapsed}},
		MatchedCount:    3,
		Truncated:       true,
		UnreadableCount: 2,
	}
}

func TestProcessSnapshotToolIsReadOnly(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "process_snapshot" {
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("process_snapshot annotations = %+v, want ReadOnlyHint", tool.Annotations)
			}
			return
		}
	}
	t.Fatal("process_snapshot is not listed")
}

func TestProcessSnapshotToolForwardsParamsAndReturnsResult(t *testing.T) {
	e := newBatchEnv(t)
	var mu sync.Mutex
	var gotParams string
	e.addDevice("pine", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		if req.Method != proto.MethodProcessSnapshot {
			return nil, nil, false
		}
		mu.Lock()
		gotParams = string(req.Params)
		mu.Unlock()
		raw, err := json.Marshal(processSnapshotFixture())
		if err != nil {
			panic(err)
		}
		return raw, nil, true
	})

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "process_snapshot", Arguments: map[string]any{
		"device_id": "pine", "filter": "x", "sort": "memory", "limit": 5,
	}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", errorText(t, res))
	}
	mu.Lock()
	defer mu.Unlock()
	if want := `{"filter":"x","sort":"memory","limit":5}`; gotParams != want {
		t.Errorf("Agent params = %s, want %s", gotParams, want)
	}
	var got proto.ProcessSnapshotResult
	if err := unmarshalStructured(res.StructuredContent, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if want := processSnapshotFixture(); !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
}

func TestProcessSnapshotToolSurfacesAgentError(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("pine", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: `sort "bogus" is not one of pid, cpu, memory, elapsed`}, true
	})
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "process_snapshot", Arguments: map[string]any{"device_id": "pine", "sort": "bogus"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if text := errorText(t, res); !strings.Contains(text, "invalid_request") || !strings.Contains(text, `sort "bogus" is not one of pid, cpu, memory, elapsed`) {
		t.Fatalf("error text = %q, want the invalid_request code and message", text)
	}
}

func TestAuditProcessSnapshotRecordsOnlyDevice(t *testing.T) {
	e := newAuditEnv(t)
	e.addDevice("pine")
	res := e.call("ua", "process_snapshot", map[string]any{"device_id": "pine", "filter": "super-secret-token"})
	if res["isError"] == true {
		t.Fatalf("process_snapshot failed: %v", res)
	}
	r := e.onlyRecord()
	if r.Tool != "process_snapshot" || r.DeviceID != "pine" || r.Command != "" || r.Path != "" {
		t.Errorf("record = %+v, want only tool and device_id", r)
	}
	if strings.Contains(e.raw(), "super-secret-token") {
		t.Errorf("audit log contains the filter text:\n%s", e.raw())
	}
}
