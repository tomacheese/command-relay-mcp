package gateway

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func hostOverviewFixture() proto.HostOverviewResult {
	uptime := uint64(90061)
	return proto.HostOverviewResult{
		OS: "windows", Arch: "amd64", OSName: "Windows 11", OSVersion: "10.0.26200",
		UptimeSeconds: &uptime,
		Memory:        &proto.HostMemory{TotalBytes: 17179869184, AvailableBytes: 8589934592},
		Disks:         []proto.HostDisk{{Path: `C:\`, TotalBytes: 512110190592, FreeBytes: 256055095296}},
	}
}

func hostOverviewReply(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
	if req.Method != proto.MethodHostOverview {
		return nil, nil, false
	}
	raw, err := json.Marshal(hostOverviewFixture())
	if err != nil {
		panic(err)
	}
	return raw, nil, true
}

func TestHostOverviewToolIsReadOnlyWithDeviceIDOnlyInput(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "host_overview" {
			continue
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("host_overview annotations = %+v, want ReadOnlyHint", tool.Annotations)
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal schema: %v", err)
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("unmarshal schema: %v", err)
		}
		if len(schema.Properties) != 1 || schema.Properties["device_id"] == nil {
			t.Errorf("host_overview input properties = %v, want only device_id", schema.Properties)
		}
		return
	}
	t.Fatal("host_overview is not listed")
}

func TestHostOverviewToolReturnsTypedResult(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("win", hostOverviewReply)

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "host_overview", Arguments: map[string]any{"device_id": "win"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", errorText(t, res))
	}
	var got proto.HostOverviewResult
	if err := unmarshalStructured(res.StructuredContent, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if want := hostOverviewFixture(); !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
}

func TestHostOverviewToolSurfacesUnsupported(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("linux", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "host_overview is not implemented on linux"}, true
	})

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "host_overview", Arguments: map[string]any{"device_id": "linux"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if text := errorText(t, res); !strings.Contains(text, "unsupported") || !strings.Contains(text, "host_overview is not implemented on linux") {
		t.Fatalf("error text = %q, want the unsupported code and message", text)
	}
}

func TestBatchCallAcceptsHostOverviewFanOut(t *testing.T) {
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
		var got proto.HostOverviewResult
		if err := unmarshalStructured(item.Result, &got); err != nil || item.Status != "ok" {
			t.Fatalf("item = %+v (unmarshal error %v)", item, err)
		}
		if got.OSName != "Windows 11" {
			t.Errorf("device %s OSName = %q", item.DeviceID, got.OSName)
		}
	}
}

func linuxHostOverviewFixture() proto.HostOverviewResult {
	uptime := uint64(0)
	docker, tmux := true, false
	return proto.HostOverviewResult{
		OS: "linux", Arch: "amd64", OSName: "Ubuntu", OSVersion: "24.04", Hostname: "pine",
		UptimeSeconds:   &uptime,
		LoadAverage:     &proto.HostLoadAverage{One: 0.5, Five: 0.25, Fifteen: 0.125},
		Memory:          &proto.HostMemory{TotalBytes: 16777216, AvailableBytes: 8388608},
		Disks:           []proto.HostDisk{{Path: "/", FSType: "ext4", TotalBytes: 1000, FreeBytes: 400}},
		DisksIncomplete: true,
		Docker:          &docker,
		Tmux:            &tmux,
	}
}

func TestHostOverviewToolRoundTripsLinuxFields(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("linux", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		raw, err := json.Marshal(linuxHostOverviewFixture())
		if err != nil {
			panic(err)
		}
		return raw, nil, true
	})

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "host_overview", Arguments: map[string]any{"device_id": "linux"}})
	if err != nil || res.IsError {
		t.Fatalf("host_overview: err=%v res=%+v", err, res)
	}
	var got proto.HostOverviewResult
	if err := unmarshalStructured(res.StructuredContent, &got); err != nil {
		t.Fatal(err)
	}
	if want := linuxHostOverviewFixture(); !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	if got.UptimeSeconds == nil || *got.UptimeSeconds != 0 {
		t.Fatalf("uptime_seconds 0 was lost: %v", got.UptimeSeconds)
	}
}

func TestHostOverviewToolOmitsFieldsTheAgentOmitted(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return json.RawMessage(`{"os":"windows","arch":"amd64","docker":false,"tmux":false}`), nil, true
	})

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "host_overview", Arguments: map[string]any{"device_id": "a"}})
	if err != nil || res.IsError {
		t.Fatalf("host_overview: err=%v res=%+v", err, res)
	}
	fields, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("structured content = %T, want an object", res.StructuredContent)
	}
	if len(fields) != 4 || fields["os"] != "windows" || fields["arch"] != "amd64" || fields["docker"] != false || fields["tmux"] != false {
		t.Fatalf("structured content = %v, want exactly os, arch, docker and tmux", fields)
	}
}
