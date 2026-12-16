package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type auditEnv struct {
	t     *testing.T
	reg   *Registry
	wsURL string
	mcp   string
	path  string
	audit *AuditLog
}

func newAuditEnv(t *testing.T) *auditEnv {
	t.Helper()
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	t.Cleanup(wsSrv.Close)
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	audit, err := NewAuditLog(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { audit.Close() })
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg, WithAuditLog(audit)))
	t.Cleanup(mcpSrv.Close)
	return &auditEnv{t: t, reg: reg, wsURL: wsSrv.URL, mcp: mcpSrv.URL, path: path, audit: audit}
}

func (e *auditEnv) addDevice(id string) {
	e.t.Helper()
	(&batchEnv{t: e.t, reg: e.reg, wsURL: e.wsURL}).addDevice(id, echoReply)
}

// call posts one stateless tools/call and returns the JSON-RPC result.
func (e *auditEnv) call(userAgent, tool string, args map[string]any) map[string]any {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	return e.post(userAgent, body, nil)
}

func (e *auditEnv) post(userAgent string, body []byte, extra map[string]string) map[string]any {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.mcp, bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("User-Agent", userAgent)
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var rpc struct {
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal(data, &rpc); err != nil {
		e.t.Fatalf("response %q: %v", data, err)
	}
	return rpc.Result
}

func (e *auditEnv) raw() string {
	e.t.Helper()
	data, err := os.ReadFile(e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

func (e *auditEnv) records() []AuditRecord {
	e.t.Helper()
	var out []AuditRecord
	for _, line := range strings.Split(strings.TrimSuffix(e.raw(), "\n"), "\n") {
		if line == "" {
			continue
		}
		var r AuditRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			e.t.Fatalf("audit line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func (e *auditEnv) onlyRecord() AuditRecord {
	e.t.Helper()
	recs := e.records()
	if len(recs) != 1 {
		e.t.Fatalf("got %d audit records, want 1:\n%s", len(recs), e.raw())
	}
	return recs[0]
}

func TestAudit_CommandExecWritesOneRecord(t *testing.T) {
	e := newAuditEnv(t)
	e.addDevice("pine")
	before := time.Now().UTC().Add(-time.Second)
	res := e.call("ua-1", "command_exec", map[string]any{"device_id": "pine", "command": "ls -l", "kill_on_timeout": false})
	if res["isError"] == true {
		t.Fatalf("command_exec failed: %v", res)
	}
	r := e.onlyRecord()
	ts, err := time.Parse(time.RFC3339Nano, r.Time)
	if err != nil || ts.Before(before) || ts.Location() != time.UTC {
		t.Fatalf("time %q err=%v, want a recent UTC RFC 3339 time", r.Time, err)
	}
	if r.DurationMs < 0 || r.DurationMs > 5000 {
		t.Fatalf("duration_ms = %d", r.DurationMs)
	}
	want := AuditRecord{Time: r.Time, DurationMs: r.DurationMs, Client: "ua-1", Tool: "command_exec", DeviceID: "pine", Outcome: "success", Command: "ls -l"}
	if r != want {
		t.Fatalf("record = %+v, want %+v", r, want)
	}
}

func TestAudit_ErrorOutcomesCarryCodes(t *testing.T) {
	e := newAuditEnv(t)
	e.call("ua", "command_exec", map[string]any{"device_id": "ghost", "command": "id", "kill_on_timeout": false})
	e.call("ua", "command_exec", map[string]any{"device_id": "ghost", "command": 42, "kill_on_timeout": false})
	e.call("ua", "no_such_tool", map[string]any{"device_id": "ghost"})
	recs := e.records()
	if len(recs) != 3 {
		t.Fatalf("got %d records, want 3:\n%s", len(recs), e.raw())
	}
	wantCodes := []string{"device_offline", "invalid_request", "protocol_error"}
	for i, code := range wantCodes {
		if recs[i].Outcome != "error" || recs[i].ErrorCode != code {
			t.Fatalf("record %d = %+v, want outcome=error error_code=%s", i, recs[i], code)
		}
	}
	if recs[0].Command != "id" || recs[0].DeviceID != "ghost" {
		t.Fatalf("offline record = %+v, want command and device_id kept", recs[0])
	}
	if recs[1].Command != "" || recs[1].DeviceID != "ghost" {
		t.Fatalf("invalid record = %+v, want device_id kept and the mistyped command dropped", recs[1])
	}
}

func TestAudit_FileToolsRecordPathsOnly(t *testing.T) {
	e := newAuditEnv(t)
	e.addDevice("pine")
	e.call("ua", "file_write", map[string]any{"device_id": "pine", "path": "/tmp/a.txt", "content_base64": "aGVsbG8="})
	e.call("ua", "file_move", map[string]any{"device_id": "pine", "from": "/tmp/a.txt", "to": "/tmp/b.txt"})
	recs := e.records()
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2:\n%s", len(recs), e.raw())
	}
	if recs[0].Tool != "file_write" || recs[0].Path != "/tmp/a.txt" || recs[0].DestPath != "" {
		t.Fatalf("file_write record = %+v", recs[0])
	}
	if recs[1].Tool != "file_move" || recs[1].Path != "/tmp/a.txt" || recs[1].DestPath != "/tmp/b.txt" {
		t.Fatalf("file_move record = %+v", recs[1])
	}
}

func TestAudit_LongCommandIsTruncated(t *testing.T) {
	e := newAuditEnv(t)
	e.addDevice("pine")
	e.call("ua", "command_exec", map[string]any{"device_id": "pine", "command": strings.Repeat("x", 600), "kill_on_timeout": false})
	r := e.onlyRecord()
	if r.Command != strings.Repeat("x", 512) || !r.CommandTruncated {
		t.Fatalf("command len=%d truncated=%v, want 512 and true", len(r.Command), r.CommandTruncated)
	}
}

func TestAudit_NeverRecordsEnvPayloadsOrTypedText(t *testing.T) {
	e := newAuditEnv(t)
	e.addDevice("pine")
	secrets := []string{"ENV-SECRET-NAME", "env-secret-value", "Y29udGVudC1zZWNyZXQ=", "stdin-secret-data", "typed-secret-text", "grep-secret-pattern"}
	e.call("ua", "command_exec", map[string]any{"device_id": "pine", "command": "true", "env": map[string]string{secrets[0]: secrets[1]}, "kill_on_timeout": false})
	e.call("ua", "file_write", map[string]any{"device_id": "pine", "path": "/tmp/s", "content_base64": secrets[2]})
	e.call("ua", "process_write", map[string]any{"device_id": "pine", "process_id": "p1", "data": secrets[3]})
	e.call("ua", "tmux_send", map[string]any{"device_id": "pine", "pane_id": "%1", "text": secrets[4]})
	e.call("ua", "content_grep", map[string]any{"device_id": "pine", "root": "/srv", "pattern": secrets[5]})
	if got := len(e.records()); got != 5 {
		t.Fatalf("got %d records, want 5:\n%s", got, e.raw())
	}
	for _, s := range secrets {
		if strings.Contains(e.raw(), s) {
			t.Fatalf("audit log contains %q:\n%s", s, e.raw())
		}
	}
}

func TestAudit_BatchWritesOneRecordPerExpandedCall(t *testing.T) {
	e := newAuditEnv(t)
	e.addDevice("a")
	e.addDevice("b")
	res := e.call("ua-batch", "batch_call", map[string]any{"calls": []map[string]any{
		{"tool": "command_exec", "device_ids": []string{"a", "b"}, "arguments": map[string]any{"command": "uptime", "kill_on_timeout": false}},
		{"tool": "no_such_tool"},
		{"tool": "file_read", "arguments": map[string]any{"device_id": "ghost", "path": "/etc/hostname"}},
	}})
	if res["isError"] == true {
		t.Fatalf("batch_call failed: %v", res)
	}
	recs := e.records()
	if len(recs) != 4 {
		t.Fatalf("got %d records, want 4:\n%s", len(recs), e.raw())
	}
	type want struct{ tool, device, outcome, code, command, path string }
	wants := []want{
		{"command_exec", "a", "success", "", "uptime", ""},
		{"command_exec", "b", "success", "", "uptime", ""},
		{"no_such_tool", "", "error", "invalid_request", "", ""},
		{"file_read", "ghost", "error", "device_offline", "", "/etc/hostname"},
	}
	for i, w := range wants {
		r := recs[i]
		got := want{r.Tool, r.DeviceID, r.Outcome, r.ErrorCode, r.Command, r.Path}
		if got != w || r.Client != "ua-batch" {
			t.Fatalf("record %d = %+v (client %q), want %+v with client ua-batch", i, got, r.Client, w)
		}
	}
}

func TestAudit_FailedBatchCallWritesOneBatchRecord(t *testing.T) {
	e := newAuditEnv(t)
	res := e.call("ua", "batch_call", map[string]any{"calls": []map[string]any{}})
	if res["isError"] != true {
		t.Fatalf("batch_call with no calls should fail: %v", res)
	}
	r := e.onlyRecord()
	if r.Tool != "batch_call" || r.Outcome != "error" || r.ErrorCode != "tool_error" {
		t.Fatalf("record = %+v, want tool=batch_call outcome=error error_code=tool_error", r)
	}
}

func TestAudit_ClientNamedBatchCallIsStillAudited(t *testing.T) {
	e := newAuditEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "batch-call", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: e.mcp}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "devices_list"}); err != nil {
		t.Fatal(err)
	}
	if r := e.onlyRecord(); r.Tool != "devices_list" || r.Outcome != "success" {
		t.Fatalf("record = %+v", r)
	}
}

func TestAudit_ClientNameFromRequestMetaThenUserAgentThenUnknown(t *testing.T) {
	e := newAuditEnv(t)
	meta := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"devices_list","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"meta-client","version":"1"}}}}`
	e.post("ua-ignored", []byte(meta), map[string]string{"Mcp-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "devices_list"})
	e.call("ua-fallback", "devices_list", map[string]any{})
	e.call("", "devices_list", map[string]any{})
	recs := e.records()
	if len(recs) != 3 {
		t.Fatalf("got %d records, want 3:\n%s", len(recs), e.raw())
	}
	for i, want := range []string{"meta-client", "ua-fallback", "unknown"} {
		if recs[i].Client != want {
			t.Fatalf("record %d client = %q, want %q", i, recs[i].Client, want)
		}
	}
}

func TestAudit_WriteFailureDoesNotChangeTheToolResult(t *testing.T) {
	e := newAuditEnv(t)
	e.addDevice("pine")
	if err := e.audit.Close(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	res := e.call("ua", "command_exec", map[string]any{"device_id": "pine", "command": "true", "kill_on_timeout": false})
	if res["isError"] == true {
		t.Fatalf("tool call failed because the audit log did: %v", res)
	}
	if !strings.Contains(buf.String(), "gateway: audit: write failed: ") {
		t.Fatalf("log output %q, want a write failed line", buf.String())
	}
}

func TestAudit_UnsetPathWritesToStandardLogAndLeavesResultsUnchanged(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	reg := NewRegistry()
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	defer mcpSrv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "v0"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "devices_list"})
	if err != nil || res.IsError {
		t.Fatalf("devices_list err=%v res=%+v", err, res)
	}
	if !strings.Contains(buf.String(), `gateway: audit: {"time":"`) || !strings.Contains(buf.String(), `"tool":"devices_list"`) {
		t.Fatalf("log output %q, want an audit line for devices_list", buf.String())
	}
}
