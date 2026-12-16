package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"command-relay-mcp/internal/version"
	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeAgentServer is a real WS server acting as the Agent side, so this
// test exercises the MCP<->Registry<->AgentConn wiring end to end.
func newFakeAgentServer(t *testing.T, reg *Registry) *httptest.Server {
	verify := func(secret string) bool { return true }
	return httptest.NewServer(NewWSServer(reg, verify))
}

func TestMCPServer_DevicesListAndPing(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()

	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()

	handler := NewMCPHTTPHandlerNoAuth(reg)
	mcpSrv := httptest.NewServer(handler)
	defer mcpSrv.Close()

	transport := &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "devices_list"})
	if err != nil {
		t.Fatalf("CallTool devices_list: %v", err)
	}
	if res.IsError {
		t.Fatalf("devices_list returned tool error: %+v", res.Content)
	}
	var listOut DevicesListResult
	if err := unmarshalStructured(res.StructuredContent, &listOut); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(listOut.Devices) != 1 || listOut.Devices[0].DeviceID != "pine" {
		t.Fatalf("devices = %+v", listOut.Devices)
	}

	res2, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "device_ping", Arguments: map[string]any{"device_id": "pine"}})
	if err != nil {
		t.Fatalf("CallTool device_ping: %v", err)
	}
	if res2.IsError {
		t.Fatalf("device_ping returned tool error: %+v", res2.Content)
	}
}

var tmuxInputToolNames = map[string]bool{"tmux_send": true, "tmux_new_session": true, "tmux_kill_session": true}

func TestMCPServer_TmuxInputToolsAreMutatingAndRouteToAgent(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()

	transport := &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	found := map[string]*mcp.Tool{}
	for _, tool := range tools.Tools {
		if tmuxInputToolNames[tool.Name] {
			found[tool.Name] = tool
		}
	}
	if len(found) != len(tmuxInputToolNames) {
		t.Fatalf("tmux input tools listed = %d, want %d", len(found), len(tmuxInputToolNames))
	}
	for name, tool := range found {
		if tool.Annotations != nil && tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %q claims ReadOnlyHint", name)
		}
		schemaJSON, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal %q input schema: %v", name, err)
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(schemaJSON, &schema); err != nil {
			t.Fatalf("unmarshal %q input schema: %v", name, err)
		}
		if _, ok := schema.Properties["command"]; ok {
			t.Errorf("tool %q exposes a free-form command input", name)
		}
	}
	if send := found["tmux_send"]; send.Annotations != nil && send.Annotations.DestructiveHint != nil {
		t.Errorf("tmux_send sets DestructiveHint = %v, want it unset like command_exec", *send.Annotations.DestructiveHint)
	}
	if created := found["tmux_new_session"]; created.Annotations == nil || created.Annotations.DestructiveHint == nil || *created.Annotations.DestructiveHint {
		t.Errorf("tmux_new_session annotations = %+v, want DestructiveHint false", created.Annotations)
	}
	if killed := found["tmux_kill_session"]; killed.Annotations == nil || killed.Annotations.DestructiveHint == nil || !*killed.Annotations.DestructiveHint {
		t.Errorf("tmux_kill_session annotations = %+v, want DestructiveHint true", killed.Annotations)
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "tmux_send",
		Arguments: map[string]any{
			"device_id": "pine",
			"pane_id":   "%3",
			"steps":     []map[string]any{{"text": "echo hi"}, {"key": "Enter"}},
		},
	})
	if err != nil {
		t.Fatalf("CallTool tmux_send: %v", err)
	}
	if result.IsError {
		t.Fatalf("tmux_send returned tool error: %+v", result.Content)
	}
	var output agent.TmuxSendResult
	if err := unmarshalStructured(result.StructuredContent, &output); err != nil {
		t.Fatalf("unmarshal tmux_send result: %v", err)
	}
	if output.StepsSent != 2 {
		t.Fatalf("steps_sent = %d, want 2", output.StepsSent)
	}
	if d.lastTmuxMethod != proto.MethodTmuxSend {
		t.Fatalf("Agent method = %q, want %q", d.lastTmuxMethod, proto.MethodTmuxSend)
	}
	if want := `{"pane_id":"%3","steps":[{"text":"echo hi"},{"key":"Enter"}]}`; d.lastTmuxParams != want {
		t.Fatalf("Agent params = %s, want %s", d.lastTmuxParams, want)
	}
}

func TestMCPServer_ReadQueryToolsAreReadOnlyAndRouteToAgent(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()

	transport := &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	readToolCount := 0
	for _, tool := range tools.Tools {
		if strings.HasPrefix(tool.Name, "git_") || strings.HasPrefix(tool.Name, "github_") || strings.HasPrefix(tool.Name, "docker_") || strings.HasPrefix(tool.Name, "systemd_") || strings.HasPrefix(tool.Name, "journal_") || (strings.HasPrefix(tool.Name, "tmux_") && !tmuxInputToolNames[tool.Name]) {
			readToolCount++
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("tool %q is missing ReadOnlyHint", tool.Name)
			}
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			schemaJSON, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatalf("marshal %q input schema: %v", tool.Name, err)
			}
			if err := json.Unmarshal(schemaJSON, &schema); err != nil {
				t.Fatalf("unmarshal %q input schema: %v", tool.Name, err)
			}
			if _, ok := schema.Properties["command"]; ok {
				t.Errorf("tool %q exposes a free-form command input", tool.Name)
			}
		}
	}
	if readToolCount != 19 {
		t.Fatalf("read query tools = %d, want 19", readToolCount)
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "git_status",
		Arguments: map[string]any{
			"device_id":       "pine",
			"repository_path": "/tmp/repository",
		},
	})
	if err != nil {
		t.Fatalf("CallTool git_status: %v", err)
	}
	if result.IsError {
		t.Fatalf("git_status returned tool error: %+v", result.Content)
	}
	var output agent.ReadQueryResult
	if err := unmarshalStructured(result.StructuredContent, &output); err != nil {
		t.Fatalf("unmarshal git_status result: %v", err)
	}
	if output.Stdout != "read query result" {
		t.Fatalf("stdout = %q, want fake Agent result", output.Stdout)
	}
}

func TestMCPServer_ScheduledTasksRoutesToDeviceWithLimit(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var found *mcp.Tool
	for _, tool := range tools.Tools {
		if tool.Name == "scheduled_tasks" {
			found = tool
		}
	}
	if found == nil {
		t.Fatal("scheduled_tasks is not registered")
	}
	if found.Annotations == nil || !found.Annotations.ReadOnlyHint {
		t.Errorf("scheduled_tasks annotations = %+v, want ReadOnlyHint", found.Annotations)
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "scheduled_tasks",
		Arguments: map[string]any{"device_id": "pine", "limit": 25},
	})
	if err != nil {
		t.Fatalf("CallTool scheduled_tasks: %v", err)
	}
	if result.IsError {
		t.Fatalf("scheduled_tasks returned tool error: %+v", result.Content)
	}
	if want := `{"operation":"scheduled_tasks","limit":25}`; d.lastReadQueryParams != want {
		t.Fatalf("Agent params = %s, want %s", d.lastReadQueryParams, want)
	}
}

func TestMCPServer_SystemdScopeIsForwardedOnlyWhenSet(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"systemd_timers", map[string]any{"device_id": "pine", "scope": "system"}, `{"operation":"systemd_timers","scope":"system"}`},
		{"systemd_timers", map[string]any{"device_id": "pine"}, `{"operation":"systemd_timers"}`},
		{"systemd_units", map[string]any{"device_id": "pine"}, `{"operation":"systemd_units"}`},
		{"systemd_units", map[string]any{"device_id": "pine", "scope": "system"}, `{"operation":"systemd_units","scope":"system"}`},
		{"systemd_status", map[string]any{"device_id": "pine", "unit": "cron.service", "scope": "system"}, `{"operation":"systemd_status","unit":"cron.service","scope":"system"}`},
		{"journal_query", map[string]any{"device_id": "pine", "unit": "cron.service", "scope": "system"}, `{"operation":"journal_query","unit":"cron.service","scope":"system"}`},
	}
	for _, tc := range cases {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil {
			t.Fatalf("CallTool %s: %v", tc.tool, err)
		}
		if result.IsError {
			t.Fatalf("%s returned tool error: %+v", tc.tool, result.Content)
		}
		if d.lastReadQueryParams != tc.want {
			t.Errorf("%s Agent params = %s, want %s", tc.tool, d.lastReadQueryParams, tc.want)
		}
	}
}

func TestMCPServer_CommandExecCarriesClientContextID(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()

	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()

	handler := NewMCPHTTPHandlerNoAuth(reg)
	mcpSrv := httptest.NewServer(handler)
	defer mcpSrv.Close()

	transport := &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "command_exec",
		Arguments: map[string]any{"device_id": "pine", "command": "true", "client_context_id": "ctx-1", "kill_on_timeout": false},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("command_exec returned tool error: %+v", res.Content)
	}

	if d.lastClientContextID != "ctx-1" {
		t.Fatalf("lastClientContextID = %q, want %q", d.lastClientContextID, "ctx-1")
	}
}

func TestMCPServer_FileReadRoutesToDevice(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()

	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()

	handler := NewMCPHTTPHandlerNoAuth(reg)
	mcpSrv := httptest.NewServer(handler)
	defer mcpSrv.Close()

	transport := &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "file_read",
		Arguments: map[string]any{"device_id": "pine", "path": "/tmp/x"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("file_read returned tool error: %+v", res.Content)
	}
	var out agent.FileReadResult
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.ContentBase64 != "aGVsbG8=" {
		t.Fatalf("ContentBase64 = %q", out.ContentBase64)
	}
}

func TestMCPServer_FileReadForwardsOffsetAndMaxBytes(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()

	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()

	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "file_read",
		Arguments: map[string]any{"device_id": "pine", "path": "/tmp/x", "offset": 1024, "max_bytes": 25600},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("file_read returned tool error: %+v", res.Content)
	}
	var got agent.FileReadParams
	if err := json.Unmarshal(d.lastFileReadParams, &got); err != nil {
		t.Fatalf("unmarshal forwarded params %s: %v", d.lastFileReadParams, err)
	}
	if got.Path != "/tmp/x" || got.Offset == nil || *got.Offset != 1024 || got.MaxBytes == nil || *got.MaxBytes != 25600 {
		t.Fatalf("forwarded params = %s, want path /tmp/x offset 1024 max_bytes 25600", d.lastFileReadParams)
	}
}

func TestMCPServer_FileReadForwardsSnapshotFields(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	for _, args := range []map[string]any{
		{"device_id": "pine", "path": "/tmp/x", "snapshot": true},
		{"device_id": "pine", "path": "/tmp/x", "snapshot_id": "abc", "offset": 8},
	} {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "file_read", Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("file_read(%v): err=%v res=%+v", args, err, res)
		}
		var got agent.FileReadParams
		if err := json.Unmarshal(d.lastFileReadParams, &got); err != nil {
			t.Fatalf("unmarshal forwarded params %s: %v", d.lastFileReadParams, err)
		}
		wantID, _ := args["snapshot_id"].(string)
		wantSnapshot, _ := args["snapshot"].(bool)
		if got.Path != "/tmp/x" || got.Snapshot != wantSnapshot || got.SnapshotID != wantID {
			t.Fatalf("forwarded params = %s, want snapshot=%v snapshot_id=%q", d.lastFileReadParams, wantSnapshot, wantID)
		}
	}
}

func TestMCPServer_FileUploadForwardsParamsAndReturnsResult(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "file_upload", Arguments: map[string]any{
		"device_id": "pine", "path": "/tmp/big", "upload_id": "u-1", "offset": 8, "content_base64": "YWJj",
		"expected_chunk_sha256": "cc", "commit": true, "expected_sha256": "ff",
	}})
	if err != nil || res.IsError {
		t.Fatalf("file_upload: err=%v res=%+v", err, res)
	}
	var got agent.FileUploadParams
	if err := json.Unmarshal(d.lastFileUploadParams, &got); err != nil {
		t.Fatalf("unmarshal forwarded params %s: %v", d.lastFileUploadParams, err)
	}
	if got.Path != "/tmp/big" || got.UploadID != "u-1" || got.Offset == nil || *got.Offset != 8 || got.ContentBase64 != "YWJj" ||
		got.ExpectedChunkSHA256 != "cc" || !got.Commit || got.ExpectedSHA256 != "ff" {
		t.Fatalf("forwarded params = %s", d.lastFileUploadParams)
	}
	var out agent.FileUploadResult
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal result %s: %v", raw, err)
	}
	if out.Received != 4 || out.ChunkSHA256 != "c" || out.SHA256 != "s" || !out.Committed {
		t.Fatalf("result = %+v", out)
	}
}

func TestMCPServer_FileDownloadForwardsParamsAndReturnsResult(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "file_download" && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Fatalf("file_download annotations = %+v, want ReadOnlyHint", tool.Annotations)
		}
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "file_download", Arguments: map[string]any{
		"device_id": "pine", "path": "/tmp/big", "download_id": "d1", "offset": 4, "max_bytes": 3, "encoding": "gzip",
	}})
	if err != nil || res.IsError {
		t.Fatalf("file_download: err=%v res=%+v", err, res)
	}
	var got agent.FileDownloadParams
	if err := json.Unmarshal(d.lastFileDownloadParams, &got); err != nil {
		t.Fatalf("unmarshal forwarded params %s: %v", d.lastFileDownloadParams, err)
	}
	if got.Path != "/tmp/big" || got.DownloadID != "d1" || got.Offset == nil || *got.Offset != 4 || got.MaxBytes == nil || *got.MaxBytes != 3 || got.Encoding != "gzip" {
		t.Fatalf("forwarded params = %s", d.lastFileDownloadParams)
	}
	var out agent.FileDownloadResult
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal result %s: %v", raw, err)
	}
	if out.DownloadID != "d1" || out.Size != 9 || out.SHA256 != "s" || out.Chunk == nil || out.Chunk.Encoding != "gzip" || out.Chunk.Length != 3 || !out.Chunk.HasMore {
		t.Fatalf("result = %+v", out)
	}

	res, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "file_download", Arguments: map[string]any{"device_id": "pine", "path": "/tmp/big"}})
	if err != nil || res.IsError {
		t.Fatalf("file_download start: err=%v res=%+v", err, res)
	}
	if string(d.lastFileDownloadParams) != `{"path":"/tmp/big"}` {
		t.Fatalf("forwarded start params = %s, want only path", d.lastFileDownloadParams)
	}
}

func TestMCPServer_AcceptsRequestWithNoCredentials(t *testing.T) {
	reg := NewRegistry()
	handler := NewMCPHTTPHandlerNoAuth(reg)
	mcpSrv := httptest.NewServer(handler)
	defer mcpSrv.Close()

	resp, err := http.Post(mcpSrv.URL, "application/json", nil)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		t.Fatalf("status = %d, want no auth-based rejection", resp.StatusCode)
	}
}

// TestMCPServer_InitializeRespondsWithJSONNotSSE verifies a single-shot
// request gets back application/json rather than text/event-stream (see
// NewMCPHTTPHandlerNoAuth for why).
func TestMCPServer_InitializeRespondsWithJSONNotSSE(t *testing.T) {
	reg := NewRegistry()
	handler := NewMCPHTTPHandlerNoAuth(reg)
	mcpSrv := httptest.NewServer(handler)
	defer mcpSrv.Close()

	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`
	req, err := http.NewRequest(http.MethodPost, mcpSrv.URL, strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
}

// TestMCPServer_StatelessProtocolToolsListSucceeds verifies the modern
// per-request "_meta" protocol-version style gets a 200, not the 400 a
// non-stateless server returns for it.
func TestMCPServer_StatelessProtocolToolsListSucceeds(t *testing.T) {
	reg := NewRegistry()
	handler := NewMCPHTTPHandlerNoAuth(reg)
	mcpSrv := httptest.NewServer(handler)
	defer mcpSrv.Close()

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, err := http.NewRequest(http.MethodPost, mcpSrv.URL, strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/list")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

// TestNewMCPMux_UnrelatedPathGets404 verifies an unrelated well-known
// path (e.g. OAuth discovery) gets a plain 404, not the MCP handler's
// own 400.
func TestNewMCPMux_UnrelatedPathGets404(t *testing.T) {
	reg := NewRegistry()
	mcpSrv := httptest.NewServer(NewMCPMux(reg))
	defer mcpSrv.Close()

	resp, err := http.Get(mcpSrv.URL + "/.well-known/oauth-protected-resource/mcp")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

type testDialedDevice struct {
	ws                          *websocket.Conn
	lastClientContextID         string
	lastFileReadParams          json.RawMessage
	lastFileUploadParams        json.RawMessage
	lastFileDownloadParams      json.RawMessage
	lastDirectoryDownloadParams json.RawMessage
	lastArchiveUploadParams     json.RawMessage
	lastTmuxMethod              string
	lastTmuxParams              string
	lastReadQueryParams         string
	lastCommandParams           json.RawMessage
	lastExecGetParams           json.RawMessage
}

func newTestDialedDevice(t *testing.T, wsURL, deviceID string) *testDialedDevice {
	return newTestDialedDeviceWithHello(t, wsURL, proto.Hello{Type: proto.TypeHello, DeviceID: deviceID, OS: "linux", Arch: "amd64"})
}

func newTestDialedDeviceWithHello(t *testing.T, wsURL string, hello proto.Hello) *testDialedDevice {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+wsURL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	data, _ := json.Marshal(hello)
	if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	d := &testDialedDevice{ws: ws}
	go d.serve()
	return d
}

func (d *testDialedDevice) serve() {
	ctx := context.Background()
	for {
		_, data, err := d.ws.Read(ctx)
		if err != nil {
			return
		}
		var req proto.Request
		json.Unmarshal(data, &req)
		resp := proto.Response{Type: proto.TypeResponse, RequestID: req.RequestID}
		switch req.Method {
		case proto.MethodDevicePing:
			resp.Result = json.RawMessage(`{"status":"pong"}`)
		case proto.MethodCommandExec:
			var p struct {
				ClientContextID string `json:"client_context_id"`
			}
			json.Unmarshal(req.Params, &p)
			d.lastClientContextID = p.ClientContextID
			d.lastCommandParams = req.Params
			resp.Result = json.RawMessage(`{"process_id":"p1","os_pid":1,"stdout":"","stderr":"","exit_code":0,"timed_out":false}`)
		case proto.MethodExecutionGet:
			d.lastExecGetParams = req.Params
			resp.Result = json.RawMessage(`{"execution":{},"process":{"state":"running","exit_code":null,"stdout":"ab","stderr":"","next_stdout_offset":5,"next_stderr_offset":0,"stdout_dropped_bytes":3,"stderr_dropped_bytes":0,"has_more_output":false}}`)
		case proto.MethodReadQuery:
			d.lastReadQueryParams = string(req.Params)
			resp.Result = json.RawMessage(`{"stdout":"read query result","exit_code":0}`)
		case proto.MethodTmuxSend:
			d.lastTmuxMethod = req.Method
			d.lastTmuxParams = string(req.Params)
			resp.Result = json.RawMessage(`{"steps_sent":2}`)
		case proto.MethodFileWrite:
			resp.Result = json.RawMessage(`{}`)
		case proto.MethodFileUpload:
			d.lastFileUploadParams = req.Params
			resp.Result = json.RawMessage(`{"received":4,"chunk_sha256":"c","sha256":"s","committed":true}`)
		case proto.MethodFileDownload:
			d.lastFileDownloadParams = req.Params
			resp.Result = json.RawMessage(`{"download_id":"d1","size":9,"mtime":"2026-12-08T00:00:00Z","sha256":"s","chunk":{"offset":4,"length":3,"encoding":"gzip","content_base64":"eA==","chunk_sha256":"c","has_more":true}}`)
		case proto.MethodDirectoryDownload:
			d.lastDirectoryDownloadParams = req.Params
			resp.Result = json.RawMessage(`{"download_id":"dd1","size":9,"mtime":"2026-12-09T00:00:00Z","sha256":"s","entries":3,"skipped_symlinks":1,"skipped_other":2}`)
		case proto.MethodArchiveUpload:
			d.lastArchiveUploadParams = req.Params
			resp.Result = json.RawMessage(`{"received":4,"chunk_sha256":"c","sha256":"s","committed":true,"extracted":{"files":2,"directories":1,"bytes":16}}`)
		case proto.MethodFileRead:
			d.lastFileReadParams = req.Params
			resp.Result = json.RawMessage(`{"content_base64":"aGVsbG8=","size":5}`)
		default:
			resp.Error = &proto.RPCError{Code: proto.ErrUnsupported, Message: "test stub"}
		}
		respData, _ := json.Marshal(resp)
		d.ws.Write(ctx, websocket.MessageText, respData)
	}
}

func (d *testDialedDevice) Close() { d.ws.CloseNow() }

// rawDevicesList calls devices_list over MCP and returns each entry as a
// generic map, so tests can assert which JSON keys are present or absent.
func rawDevicesList(t *testing.T, reg *Registry) []map[string]any {
	t.Helper()
	var devices []map[string]any
	for _, d := range rawDevicesListResult(t, reg)["devices"].([]any) {
		devices = append(devices, d.(map[string]any))
	}
	return devices
}

// setGatewayVersion overrides the build-time Gateway version for one test.
func setGatewayVersion(t *testing.T, v string) {
	t.Helper()
	old := version.Version
	version.Version = v
	t.Cleanup(func() { version.Version = old })
}

// rawDevicesListResult returns the whole devices_list result, including the
// gateway block, as a generic map.
func rawDevicesListResult(t *testing.T, reg *Registry) map[string]any {
	t.Helper()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer session.Close()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "devices_list"})
	if err != nil || res.IsError {
		t.Fatalf("devices_list: err=%v res=%+v", err, res)
	}
	var out map[string]any
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func waitForDevice(t *testing.T, reg *Registry, deviceID string, connected bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := reg.Get(deviceID); ok == connected {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("device %q never reached connected=%v", deviceID, connected)
}

// registerBareDevice registers a device without a real WebSocket. The
// package's shortened keepalive would otherwise drop a real connection
// under load and make "connected" assertions flaky; devices_list only
// reads registry state, so no live transport is needed.
func registerBareDevice(reg *Registry, hello proto.Hello) {
	reg.Register(&AgentConn{deviceID: hello.DeviceID, os: hello.OS, arch: hello.Arch, agentVersion: hello.AgentVersion, capabilities: hello.Capabilities})
}

func TestMCPServer_DevicesListConnectedDeviceShowsVersionAndCapabilities(t *testing.T) {
	reg := NewRegistry()
	yes, no := true, false
	registerBareDevice(reg, proto.Hello{
		DeviceID: "pine", OS: "linux", Arch: "amd64", AgentVersion: "v1.2.3",
		Capabilities: proto.Capabilities{CommandRead: true, CommandExec: true, Docker: &yes, Tmux: &no},
	})

	devices := rawDevicesList(t, reg)
	if len(devices) != 1 {
		t.Fatalf("devices = %+v", devices)
	}
	got := devices[0]
	if got["device_id"] != "pine" || got["os"] != "linux" || got["arch"] != "amd64" || got["connected"] != true || got["agent_version"] != "v1.2.3" {
		t.Fatalf("entry = %+v", got)
	}
	if _, present := got["last_seen_at"]; present {
		t.Fatalf("connected device must not carry last_seen_at: %+v", got)
	}
	caps, _ := got["capabilities"].(map[string]any)
	sandbox, _ := caps["sandbox"].(map[string]any)
	if sandbox["supported"] != true {
		t.Fatalf("sandbox = %+v, want supported", sandbox)
	}
	if _, present := sandbox["reason"]; present {
		t.Fatalf("supported sandbox must not carry a reason: %+v", sandbox)
	}
	if caps["docker"] != true || caps["tmux"] != false {
		t.Fatalf("capabilities = %+v, want docker=true tmux=false", caps)
	}
}

func TestMCPServer_DevicesListOmitsDockerAndTmuxWhenAgentDidNotReportThem(t *testing.T) {
	reg := NewRegistry()
	registerBareDevice(reg, proto.Hello{DeviceID: "old-agent", OS: "linux", Arch: "amd64"})

	caps, _ := rawDevicesList(t, reg)[0]["capabilities"].(map[string]any)
	if _, present := caps["docker"]; present {
		t.Fatalf("docker must be omitted for an Agent that did not report it: %+v", caps)
	}
	if _, present := caps["tmux"]; present {
		t.Fatalf("tmux must be omitted for an Agent that did not report it: %+v", caps)
	}
}

func TestMCPServer_DevicesListShowsPerToolSupportOnlyWhenReported(t *testing.T) {
	reg := NewRegistry()
	registerBareDevice(reg, proto.Hello{
		DeviceID: "win", OS: "windows", Arch: "amd64",
		Capabilities: proto.Capabilities{Tools: map[string]proto.ToolSupport{
			"tmux_send":     {Reason: "tmux is not available on Windows"},
			"journal_query": {Supported: true, Reason: "cursor and order oldest are not supported on Windows"},
			"git_log":       {Supported: true},
		}},
	})
	registerBareDevice(reg, proto.Hello{DeviceID: "old-agent", OS: "linux", Arch: "amd64"})

	byID := map[string]map[string]any{}
	for _, d := range rawDevicesList(t, reg) {
		byID[d["device_id"].(string)], _ = d["capabilities"].(map[string]any)
	}
	want := map[string]any{
		"tmux_send":     map[string]any{"supported": false, "reason": "tmux is not available on Windows"},
		"journal_query": map[string]any{"supported": true, "reason": "cursor and order oldest are not supported on Windows"},
		"git_log":       map[string]any{"supported": true},
	}
	got, _ := byID["win"]["tools"].(map[string]any)
	if len(got) != len(want) {
		t.Fatalf("tools = %+v, want %+v", got, want)
	}
	for name, w := range want {
		g, _ := got[name].(map[string]any)
		if len(g) != len(w.(map[string]any)) || g["supported"] != w.(map[string]any)["supported"] || g["reason"] != w.(map[string]any)["reason"] {
			t.Fatalf("tools[%q] = %+v, want %+v", name, g, w)
		}
	}
	if _, present := byID["old-agent"]["tools"]; present {
		t.Fatalf("tools must be omitted for an Agent that did not report it: %+v", byID["old-agent"])
	}
}

func TestMCPServer_DevicesListShowsSandboxUnavailableReason(t *testing.T) {
	reg := NewRegistry()
	registerBareDevice(reg, proto.Hello{
		DeviceID: "win", OS: "windows", Arch: "amd64",
		Capabilities: proto.Capabilities{SandboxUnavailableReason: "x"},
	})

	caps, _ := rawDevicesList(t, reg)[0]["capabilities"].(map[string]any)
	sandbox, _ := caps["sandbox"].(map[string]any)
	if sandbox["supported"] != false || sandbox["reason"] != "x" {
		t.Fatalf("sandbox = %+v, want supported=false reason=x", sandbox)
	}
}

func TestMCPServer_DevicesListKeepsDisconnectedDeviceWithLastSeen(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	before := time.Now().Add(-time.Second)
	d := newTestDialedDeviceWithHello(t, wsSrv.URL, proto.Hello{
		Type: proto.TypeHello, DeviceID: "pine", OS: "linux", Arch: "amd64", AgentVersion: "v1.2.3",
		Capabilities: proto.Capabilities{CommandRead: true},
	})
	waitForDevice(t, reg, "pine", true)
	d.Close()
	waitForDevice(t, reg, "pine", false)
	after := time.Now().Add(time.Second)

	devices := rawDevicesList(t, reg)
	if len(devices) != 1 {
		t.Fatalf("devices = %+v, want the offline device kept", devices)
	}
	got := devices[0]
	if got["device_id"] != "pine" || got["connected"] != false || got["agent_version"] != "v1.2.3" {
		t.Fatalf("entry = %+v", got)
	}
	raw, ok := got["last_seen_at"].(string)
	if !ok {
		t.Fatalf("offline device must carry last_seen_at: %+v", got)
	}
	seen, err := time.Parse(time.RFC3339, raw)
	if err != nil || seen.Before(before) || seen.After(after) {
		t.Fatalf("last_seen_at = %q (err %v), want an RFC3339 time in [%v, %v]", raw, err, before, after)
	}
	if !strings.HasSuffix(raw, "Z") {
		t.Fatalf("last_seen_at = %q, want UTC", raw)
	}
}

func TestMCPServer_DevicesListIsSortedByDeviceID(t *testing.T) {
	reg := NewRegistry()
	for _, id := range []string{"zulu", "alpha"} {
		registerBareDevice(reg, proto.Hello{DeviceID: id, OS: "linux", Arch: "amd64"})
	}

	devices := rawDevicesList(t, reg)
	if len(devices) != 2 || devices[0]["device_id"] != "alpha" || devices[1]["device_id"] != "zulu" {
		t.Fatalf("devices = %+v, want [alpha zulu]", devices)
	}
}

func gatewayBlock(t *testing.T, reg *Registry) map[string]any {
	t.Helper()
	g, ok := rawDevicesListResult(t, reg)["gateway"].(map[string]any)
	if !ok {
		t.Fatal("devices_list result has no gateway object")
	}
	return g
}

func TestMCPServer_DevicesListReportsGatewayVersionAndStartTime(t *testing.T) {
	setGatewayVersion(t, "1.0.0")
	reg := NewRegistry()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now, advance := fakeClock(t0)
	reg.startedAt = t0
	reg.now = now
	advance(90 * time.Second)

	g := gatewayBlock(t, reg)
	if g["version"] != "1.0.0" || g["started_at"] != "2026-12-01T00:00:00Z" || g["uptime_seconds"] != float64(90) {
		t.Fatalf("gateway = %+v", g)
	}
}

func TestMCPServer_DevicesListUptimeIsNotNegative(t *testing.T) {
	reg := NewRegistry()
	reg.now = func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }
	reg.startedAt = time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)

	if got := gatewayBlock(t, reg)["uptime_seconds"]; got != float64(0) {
		t.Fatalf("uptime_seconds = %v, want 0", got)
	}
}

func TestMCPServer_DevicesListGatewayCountsConnectedAndKnown(t *testing.T) {
	reg := NewRegistry()
	registerBareDevice(reg, proto.Hello{DeviceID: "online", OS: "linux", Arch: "amd64"})
	off := &AgentConn{deviceID: "offline", os: "linux", arch: "amd64"}
	reg.Register(off)
	reg.Unregister(off)

	g := gatewayBlock(t, reg)
	if g["connected_devices"] != float64(1) || g["known_devices"] != float64(2) {
		t.Fatalf("gateway = %+v, want connected_devices=1 known_devices=2", g)
	}
}

func TestMCPServer_DevicesListMarksVersionSkew(t *testing.T) {
	setGatewayVersion(t, "1.0.0")
	reg := NewRegistry()
	for id, v := range map[string]string{"old": "0.9.0", "same": "1.0.0", "prefixed": "v1.0.0", "silent": ""} {
		registerBareDevice(reg, proto.Hello{DeviceID: id, OS: "linux", Arch: "amd64", AgentVersion: v})
	}

	for _, d := range rawDevicesList(t, reg) {
		skew, present := d["version_skew"]
		if d["device_id"] == "old" {
			if skew != true {
				t.Fatalf("old: version_skew = %v, want true", skew)
			}
		} else if present {
			t.Fatalf("%v: unexpected version_skew %v", d["device_id"], skew)
		}
	}
}

func TestMCPServer_DevicesListGatewayVersionWithLeadingVMatchesAgentWithout(t *testing.T) {
	setGatewayVersion(t, "v1.0.0")
	reg := NewRegistry()
	registerBareDevice(reg, proto.Hello{DeviceID: "a", OS: "linux", Arch: "amd64", AgentVersion: "1.0.0"})

	if _, present := rawDevicesList(t, reg)[0]["version_skew"]; present {
		t.Fatal("version_skew must be absent when versions differ only by a leading v")
	}
}

func TestMCPServer_DevicesListOfflineDeviceIsNeverSkewed(t *testing.T) {
	setGatewayVersion(t, "1.0.0")
	reg := NewRegistry()
	c := &AgentConn{deviceID: "a", os: "linux", arch: "amd64", agentVersion: "0.9.0"}
	reg.Register(c)
	reg.Unregister(c)

	if _, present := rawDevicesList(t, reg)[0]["version_skew"]; present {
		t.Fatal("version_skew must be absent for an offline device")
	}
}

func TestMCPServer_DevicesListDevGatewayNeverFlagsSkew(t *testing.T) {
	setGatewayVersion(t, version.DevVersion)
	reg := NewRegistry()
	registerBareDevice(reg, proto.Hello{DeviceID: "a", OS: "linux", Arch: "amd64", AgentVersion: "0.9.0"})

	if _, present := rawDevicesList(t, reg)[0]["version_skew"]; present {
		t.Fatal("version_skew must be absent when the Gateway is a dev build")
	}
}

// unmarshalStructured re-marshals a CallToolResult's StructuredContent
// (typed as `any` by the SDK) into a concrete Go struct.
func unmarshalStructured(structured any, out any) error {
	raw, err := json.Marshal(structured)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func TestMCPServer_DevicesListEmptyRegistryReturnsEmptyArray(t *testing.T) {
	res := rawDevicesListResult(t, NewRegistry())
	devices, ok := res["devices"].([]any)
	if !ok {
		t.Fatalf("devices = %#v, want an empty JSON array", res["devices"])
	}
	if len(devices) != 0 {
		t.Fatalf("devices = %#v, want empty", devices)
	}
	if got := res["gateway"].(map[string]any)["known_devices"]; got != float64(0) {
		t.Fatalf("known_devices = %#v, want 0", got)
	}
}
