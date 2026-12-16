package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectTestSession(t *testing.T) (*mcp.ClientSession, *testDialedDevice) {
	t.Helper()
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	t.Cleanup(wsSrv.Close)
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	t.Cleanup(d.Close)
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	t.Cleanup(mcpSrv.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session, d
}

func inputSchemaProperties(t *testing.T, tool *mcp.Tool) map[string]json.RawMessage {
	t.Helper()
	schemaJSON, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("marshal %q input schema: %v", tool.Name, err)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		t.Fatalf("unmarshal %q input schema: %v", tool.Name, err)
	}
	return schema.Properties
}

func TestMCPServer_AsyncIsAdvertisedByCommandExecOnly(t *testing.T) {
	session, _ := connectTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	byName := map[string]*mcp.Tool{}
	for _, tool := range tools.Tools {
		byName[tool.Name] = tool
	}
	if _, ok := inputSchemaProperties(t, byName["command_exec"])["async"]; !ok {
		t.Error("command_exec input schema has no async property")
	}
	if _, ok := inputSchemaProperties(t, byName["command_read"])["async"]; ok {
		t.Error("command_read input schema advertises async")
	}
	execGetProps := inputSchemaProperties(t, byName["execution_get"])
	for _, name := range []string{"include_output", "stdout_offset", "stderr_offset", "max_bytes"} {
		if _, ok := execGetProps[name]; !ok {
			t.Errorf("execution_get input schema has no %s property", name)
		}
	}
}

func TestMCPServer_CommandExecForwardsAsync(t *testing.T) {
	session, d := connectTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "command_exec",
		Arguments: map[string]any{"device_id": "pine", "command": "sleep 100", "async": true, "kill_on_timeout": false},
	})
	if err != nil || res.IsError {
		t.Fatalf("CallTool err=%v res=%+v", err, res)
	}
	var forwarded agent.CommandExecParams
	if err := json.Unmarshal(d.lastCommandParams, &forwarded); err != nil {
		t.Fatalf("unmarshal forwarded params: %v", err)
	}
	if !forwarded.Async || forwarded.Command != "sleep 100" {
		t.Fatalf("forwarded = %+v, want async sleep 100", forwarded)
	}
}

func TestMCPServer_ExecutionGetForwardsPollingParamsAndReturnsProcessBlock(t *testing.T) {
	session, d := connectTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "execution_get",
		Arguments: map[string]any{
			"device_id": "pine", "execution_id": "exec-1", "include_output": true,
			"stdout_offset": 5, "stderr_offset": 2, "max_bytes": 64,
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("CallTool err=%v res=%+v", err, res)
	}
	var forwarded agent.ExecutionGetParams
	if err := json.Unmarshal(d.lastExecGetParams, &forwarded); err != nil {
		t.Fatalf("unmarshal forwarded params: %v", err)
	}
	want := agent.ExecutionGetParams{ExecutionID: "exec-1", IncludeOutput: true, StdoutOffset: 5, StderrOffset: 2, MaxBytes: 64}
	if forwarded != want {
		t.Fatalf("forwarded = %+v, want %+v", forwarded, want)
	}

	var out agent.ExecutionGetResult
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if out.Process == nil || out.Process.State != "running" || out.Process.Stdout != "ab" ||
		out.Process.NextStdoutOffset != 5 || out.Process.StdoutDroppedBytes != 3 {
		t.Fatalf("process block = %+v", out.Process)
	}
}
