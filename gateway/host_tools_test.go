package gateway

import (
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const hostOverviewReplyJSON = `{"os":"linux","arch":"amd64","hostname":"h1","uptime_seconds":0,` +
	`"load_average":{"one":0.5,"five":0.25,"fifteen":0.125},` +
	`"memory":{"total_bytes":16777216,"available_bytes":8388608},` +
	`"filesystems":[{"mount_point":"/","fs_type":"ext4","total_bytes":1000,"free_bytes":400}],` +
	`"filesystems_incomplete":true,"docker":true,"tmux":false}`

func hostOverviewReply(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
	if req.Method != proto.MethodHostOverview {
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "unexpected method " + req.Method}, true
	}
	if string(req.Params) != "{}" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "params = " + string(req.Params) + ", want {}"}, true
	}
	return json.RawMessage(hostOverviewReplyJSON), nil, true
}

func TestHostOverviewTool_IsReadOnlyWithOnlyDeviceIDInput(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var tool *mcp.Tool
	for _, candidate := range tools.Tools {
		if candidate.Name == "host_overview" {
			tool = candidate
		}
	}
	if tool == nil {
		t.Fatal("host_overview is not listed")
	}
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
		t.Fatalf("host_overview annotations = %+v, want ReadOnlyHint", tool.Annotations)
	}
	schemaJSON, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		t.Fatal(err)
	}
	var props []string
	for name := range schema.Properties {
		props = append(props, name)
	}
	sort.Strings(props)
	if want := []string{"device_id"}; !reflect.DeepEqual(props, want) {
		t.Fatalf("host_overview input properties = %v, want %v", props, want)
	}
}

func TestHostOverviewTool_RoundTripsAgentResult(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", hostOverviewReply)

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "host_overview", Arguments: map[string]any{"device_id": "a"}})
	if err != nil || res.IsError {
		t.Fatalf("host_overview: err=%v res=%+v", err, res)
	}
	var out agent.HostOverviewResult
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	var want agent.HostOverviewResult
	if err := json.Unmarshal([]byte(hostOverviewReplyJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("result = %+v, want %+v", out, want)
	}
	if out.UptimeSeconds == nil || *out.UptimeSeconds != 0 || !out.FilesystemsIncomplete {
		t.Fatalf("result lost uptime_seconds 0 or filesystems_incomplete: %+v", out)
	}
}

func TestHostOverviewTool_OmitsFieldsTheAgentOmitted(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", func(string, proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return json.RawMessage(`{"os":"windows","arch":"amd64","docker":false,"tmux":false}`), nil, true
	})

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "host_overview", Arguments: map[string]any{"device_id": "a"}})
	if err != nil || res.IsError {
		t.Fatalf("host_overview: err=%v res=%+v", err, res)
	}
	fields, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("structured content = %T, want object", res.StructuredContent)
	}
	var keys []string
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if want := []string{"arch", "docker", "os", "tmux"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("structured content keys = %v, want %v", keys, want)
	}
}

func TestBatchCall_AcceptsHostOverviewAsReadOnlyFanOut(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", hostOverviewReply)
	e.addDevice("b", hostOverviewReply)

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"tool": "host_overview", "device_ids": []string{"a", "b"}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 2 {
		t.Fatalf("results = %+v, want 2", out.Results)
	}
	for _, item := range out.Results {
		if item.Status != "ok" {
			t.Fatalf("item = %+v (error %+v), want ok: host_overview is read-only so fan-out is allowed", item, item.Error)
		}
	}
}
