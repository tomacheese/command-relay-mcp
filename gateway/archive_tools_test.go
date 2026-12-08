package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectMCP(t *testing.T, reg *Registry) (context.Context, *mcp.ClientSession) {
	t.Helper()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	t.Cleanup(mcpSrv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return ctx, session
}

func TestMCPServer_ArchiveToolAnnotations(t *testing.T) {
	ctx, session := connectMCP(t, NewRegistry())
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	readOnly := map[string]bool{}
	for _, tool := range tools.Tools {
		readOnly[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	}
	if got, ok := readOnly["directory_download"]; !ok || !got {
		t.Fatalf("directory_download registered=%v read-only=%v, want both true", ok, got)
	}
	if got, ok := readOnly["archive_upload"]; !ok || got {
		t.Fatalf("archive_upload registered=%v read-only=%v, want registered and not read-only", ok, got)
	}
}

func TestMCPServer_DirectoryDownloadForwardsParamsAndReturnsResult(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	ctx, session := connectMCP(t, reg)

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "directory_download", Arguments: map[string]any{
		"device_id": "pine", "path": "/srv/tool", "max_archive_bytes": 1048576, "exclude": []string{"*.log", "node_modules"},
	}})
	if err != nil || res.IsError {
		t.Fatalf("directory_download: err=%v res=%+v", err, res)
	}
	var got agent.DirectoryDownloadParams
	if err := json.Unmarshal(d.lastDirectoryDownloadParams, &got); err != nil {
		t.Fatalf("unmarshal forwarded params %s: %v", d.lastDirectoryDownloadParams, err)
	}
	if got.Path != "/srv/tool" || got.MaxArchiveBytes == nil || *got.MaxArchiveBytes != 1048576 || len(got.Exclude) != 2 || got.Exclude[0] != "*.log" || got.DownloadID != "" {
		t.Fatalf("forwarded params = %s", d.lastDirectoryDownloadParams)
	}
	var out agent.DirectoryDownloadResult
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal result %s: %v", raw, err)
	}
	if out.DownloadID != "dd1" || out.Size != 9 || out.SHA256 != "s" || out.Entries != 3 || out.SkippedSymlinks != 1 || out.SkippedOther != 2 {
		t.Fatalf("result = %+v", out)
	}

	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "directory_download", Arguments: map[string]any{
		"device_id": "pine", "path": "/srv/tool", "download_id": "dd1", "offset": 4, "max_bytes": 3, "encoding": "gzip",
	}}); err != nil {
		t.Fatalf("chunk call: %v", err)
	}
	if want := `{"path":"/srv/tool","download_id":"dd1","offset":4,"max_bytes":3,"encoding":"gzip"}`; string(d.lastDirectoryDownloadParams) != want {
		t.Fatalf("forwarded chunk params = %s, want %s", d.lastDirectoryDownloadParams, want)
	}
}

func TestMCPServer_ArchiveUploadForwardsParamsAndReturnsResult(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	ctx, session := connectMCP(t, reg)

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "archive_upload", Arguments: map[string]any{
		"device_id": "pine", "destination": "/srv/tool", "upload_id": "u-1", "offset": 8, "content_base64": "YWJj",
		"expected_chunk_sha256": "cc", "commit": true, "expected_sha256": "ff",
	}})
	if err != nil || res.IsError {
		t.Fatalf("archive_upload: err=%v res=%+v", err, res)
	}
	var got agent.ArchiveUploadParams
	if err := json.Unmarshal(d.lastArchiveUploadParams, &got); err != nil {
		t.Fatalf("unmarshal forwarded params %s: %v", d.lastArchiveUploadParams, err)
	}
	if got.Destination != "/srv/tool" || got.UploadID != "u-1" || got.Offset == nil || *got.Offset != 8 || got.ContentBase64 != "YWJj" ||
		got.ExpectedChunkSHA256 != "cc" || !got.Commit || got.ExpectedSHA256 != "ff" {
		t.Fatalf("forwarded params = %s", d.lastArchiveUploadParams)
	}
	var out agent.ArchiveUploadResult
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal result %s: %v", raw, err)
	}
	if out.Received != 4 || out.SHA256 != "s" || !out.Committed || out.Extracted == nil || out.Extracted.Files != 2 || out.Extracted.Directories != 1 || out.Extracted.Bytes != 16 {
		t.Fatalf("result = %+v extracted=%+v", out, out.Extracted)
	}
}

func archiveReply(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
	switch req.Method {
	case proto.MethodDirectoryDownload:
		var p struct {
			MaxArchiveBytes int64 `json:"max_archive_bytes"`
		}
		json.Unmarshal(req.Params, &p)
		if p.MaxArchiveBytes == 1 {
			return nil, &proto.RPCError{Code: proto.ErrArchiveTooLarge, Message: "archive too large: the compressed archive exceeds max_archive_bytes 1"}, true
		}
		return json.RawMessage(`{"download_id":"d-` + deviceID + `","size":9,"mtime":"2026-12-09T00:00:00Z","sha256":"s","entries":1,"skipped_symlinks":0,"skipped_other":0}`), nil, true
	case proto.MethodArchiveUpload:
		return json.RawMessage(`{"received":4,"chunk_sha256":"c","committed":true}`), nil, true
	}
	return echoReply(deviceID, req)
}

func TestBatchCall_DirectoryDownloadFansOutAndArchiveUploadRunsSingly(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", archiveReply)
	e.addDevice("b", archiveReply)

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"id": "pull", "tool": "directory_download", "device_ids": []string{"a", "b"}, "arguments": map[string]any{"path": "/var/log/app", "max_archive_bytes": 1048576}},
		map[string]any{"id": "small", "tool": "directory_download", "arguments": map[string]any{"device_id": "a", "path": "/var/log/app", "max_archive_bytes": 1}},
		map[string]any{"id": "push", "tool": "archive_upload", "arguments": map[string]any{"device_id": "a", "destination": "/srv/tool", "upload_id": "u1"}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 4 {
		t.Fatalf("results = %+v, want 4", out.Results)
	}
	for i, want := range []string{"a", "b"} {
		item := out.Results[i]
		if item.ID != "pull" || item.DeviceID != want || item.Status != "ok" {
			t.Fatalf("results[%d] = %+v", i, item)
		}
	}
	small := out.Results[2]
	wantErr := BatchCallError{Code: proto.ErrArchiveTooLarge, Message: "archive too large: the compressed archive exceeds max_archive_bytes 1"}
	if small.ID != "small" || small.Status != "error" || small.Error == nil || *small.Error != wantErr {
		t.Fatalf("results[2] = %+v (error %+v), want %+v", small, small.Error, wantErr)
	}
	if push := out.Results[3]; push.ID != "push" || push.Status != "ok" {
		t.Fatalf("results[3] = %+v", push)
	}
}
