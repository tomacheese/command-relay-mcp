package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// batchFakeDevice is a fake Agent whose replies are decided per request by
// reply. Returning ok=false leaves the request unanswered, simulating a
// device that hangs.
type batchFakeDevice struct {
	ws *websocket.Conn

	mu    sync.Mutex
	calls map[string]int
}

type batchReply func(deviceID string, req proto.Request) (result json.RawMessage, rpcErr *proto.RPCError, ok bool)

func dialBatchDevice(t *testing.T, wsURL, deviceID string, reply batchReply) *batchFakeDevice {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+wsURL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial %s: %v", deviceID, err)
	}
	hello, _ := json.Marshal(proto.Hello{Type: proto.TypeHello, DeviceID: deviceID, OS: "linux", Arch: "amd64"})
	if err := ws.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatalf("hello %s: %v", deviceID, err)
	}
	d := &batchFakeDevice{ws: ws, calls: map[string]int{}}
	t.Cleanup(func() { ws.CloseNow() })
	go func() {
		for {
			_, data, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var req proto.Request
			if json.Unmarshal(data, &req) != nil {
				continue
			}
			d.mu.Lock()
			d.calls[req.Method]++
			d.mu.Unlock()
			result, rpcErr, ok := reply(deviceID, req)
			if !ok {
				continue
			}
			resp, _ := json.Marshal(proto.Response{Type: proto.TypeResponse, RequestID: req.RequestID, Result: result, Error: rpcErr})
			ws.Write(context.Background(), websocket.MessageText, resp)
		}
	}()
	return d
}

func (d *batchFakeDevice) callCount(method string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[method]
}

// echoReply answers command.exec and read queries with a result naming the
// device, so a test can tell which device produced which result.
func echoReply(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
	switch req.Method {
	case proto.MethodCommandExec:
		return json.RawMessage(fmt.Sprintf(`{"process_id":"p","os_pid":1,"stdout":%q,"stderr":"","exit_code":0,"timed_out":false}`, deviceID)), nil, true
	case proto.MethodFileRead:
		return json.RawMessage(`{"content_base64":"aGVsbG8=","size":5}`), nil, true
	default:
		return json.RawMessage(fmt.Sprintf(`{"stdout":%q,"exit_code":0}`, deviceID)), nil, true
	}
}

type batchEnv struct {
	t       *testing.T
	reg     *Registry
	wsURL   string
	ctx     context.Context
	session *mcp.ClientSession
}

func newBatchEnv(t *testing.T) *batchEnv {
	t.Helper()
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	t.Cleanup(wsSrv.Close)
	mcpSrv := httptest.NewServer(NewMCPHTTPHandlerNoAuth(reg))
	t.Cleanup(mcpSrv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: mcpSrv.URL}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return &batchEnv{t: t, reg: reg, wsURL: wsSrv.URL, ctx: ctx, session: session}
}

// addDevice dials a fake Agent and waits until the Registry lists it.
func (e *batchEnv) addDevice(id string, reply batchReply) *batchFakeDevice {
	e.t.Helper()
	d := dialBatchDevice(e.t, e.wsURL, id, reply)
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := e.reg.Get(id); ok {
			return d
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("device %q never registered", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (e *batchEnv) batch(args map[string]any) (BatchCallResult, *mcp.CallToolResult) {
	e.t.Helper()
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "batch_call", Arguments: args})
	if err != nil {
		e.t.Fatalf("CallTool batch_call: %v", err)
	}
	var out BatchCallResult
	if !res.IsError {
		if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
			e.t.Fatalf("unmarshal batch result: %v", err)
		}
	}
	return out, res
}

func errorText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if !res.IsError {
		t.Fatalf("expected a tool error, got success: %+v", res.StructuredContent)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("error content = %T, want *mcp.TextContent", res.Content[0])
	}
	return text.Text
}

func stdoutOf(t *testing.T, item BatchCallItem) string {
	t.Helper()
	var out struct {
		Stdout string `json:"stdout"`
	}
	if err := unmarshalStructured(item.Result, &out); err != nil {
		t.Fatalf("unmarshal result of %+v: %v", item, err)
	}
	return out.Stdout
}

func TestBatchCall_FanOutLabelsEachDeviceAndReportsOffline(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", echoReply)
	e.addDevice("b", echoReply)

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"id": "ps", "tool": "docker_ps", "device_ids": []string{"a", "b", "c"}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 3 {
		t.Fatalf("results = %+v, want 3", out.Results)
	}
	for i, want := range []string{"a", "b", "c"} {
		item := out.Results[i]
		if item.Index != 0 || item.ID != "ps" || item.Tool != "docker_ps" || item.DeviceID != want {
			t.Fatalf("results[%d] labels = %+v", i, item)
		}
	}
	for _, id := range []int{0, 1} {
		item := out.Results[id]
		if item.Status != "ok" || item.Error != nil || stdoutOf(t, item) != item.DeviceID {
			t.Fatalf("results[%d] = %+v", id, item)
		}
	}
	offline := out.Results[2]
	wantErr := &BatchCallError{Code: "device_offline", Message: `device "c" is offline`}
	if offline.Status != "offline" || offline.Result != nil || offline.Error == nil || *offline.Error != *wantErr {
		t.Fatalf("offline result = %+v (error %+v)", offline, offline.Error)
	}
}

func TestBatchCall_AllDevicesCoversExactlyTheConnectedOnes(t *testing.T) {
	e := newBatchEnv(t)
	for _, id := range []string{"c", "a", "b"} {
		e.addDevice(id, echoReply)
	}

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"tool": "docker_ps", "all_devices": true},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	var got []string
	for _, item := range out.Results {
		if item.Status != "ok" {
			t.Fatalf("item = %+v", item)
		}
		got = append(got, item.DeviceID)
	}
	if want := []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("device ids = %v, want %v", got, want)
	}
}

func TestBatchCall_AllDevicesWithNoneConnectedYieldsNoResults(t *testing.T) {
	e := newBatchEnv(t)
	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"tool": "docker_ps", "all_devices": true},
	}})
	if res.IsError || len(out.Results) != 0 {
		t.Fatalf("results = %+v, error = %v", out.Results, res.IsError)
	}
}

func TestBatchCall_MixedToolsReturnUnderTheirOwnIDs(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", echoReply)

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"id": "list", "tool": "devices_list"},
		map[string]any{"id": "ps", "tool": "docker_ps", "arguments": map[string]any{"device_id": "a"}},
		map[string]any{"tool": "file_read", "arguments": map[string]any{"device_id": "a", "path": "/x"}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 3 {
		t.Fatalf("results = %+v", out.Results)
	}
	want := []struct {
		index    int
		id, tool string
		deviceID string
	}{{0, "list", "devices_list", ""}, {1, "ps", "docker_ps", "a"}, {2, "", "file_read", "a"}}
	for i, w := range want {
		item := out.Results[i]
		if item.Index != w.index || item.ID != w.id || item.Tool != w.tool || item.DeviceID != w.deviceID || item.Status != "ok" {
			t.Fatalf("results[%d] = %+v, want %+v", i, item, w)
		}
	}
	var list DevicesListResult
	if err := unmarshalStructured(out.Results[0].Result, &list); err != nil || len(list.Devices) != 1 || list.Devices[0].DeviceID != "a" {
		t.Fatalf("devices_list result = %+v (%v)", out.Results[0].Result, err)
	}
	if stdoutOf(t, out.Results[1]) != "a" {
		t.Fatalf("docker_ps result = %+v", out.Results[1].Result)
	}
}

func TestBatchCall_HangingDeviceTimesOutWithoutDiscardingOthers(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("fast", echoReply)
	e.addDevice("slow", func(string, proto.Request) (json.RawMessage, *proto.RPCError, bool) { return nil, nil, false })

	out, res := e.batch(map[string]any{
		"call_timeout_ms": 300,
		"calls":           []any{map[string]any{"tool": "docker_ps", "device_ids": []string{"slow", "fast"}}},
	})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 2 {
		t.Fatalf("results = %+v", out.Results)
	}
	slow, fast := out.Results[0], out.Results[1]
	if slow.DeviceID != "slow" || slow.Status != "error" || slow.Error == nil || slow.Error.Code != "timeout" {
		t.Fatalf("slow = %+v (error %+v)", slow, slow.Error)
	}
	if fast.DeviceID != "fast" || fast.Status != "ok" || stdoutOf(t, fast) != "fast" {
		t.Fatalf("fast = %+v", fast)
	}
}

func TestBatchCall_AgentErrorCodeIsReportedForThatCallOnly(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("ok", echoReply)
	e.addDevice("denied", func(string, proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return nil, &proto.RPCError{Code: proto.ErrPermissionDenied, Message: "no access"}, true
	})

	out, _ := e.batch(map[string]any{"calls": []any{
		map[string]any{"tool": "docker_ps", "device_ids": []string{"denied", "ok"}},
	}})
	denied, ok := out.Results[0], out.Results[1]
	if denied.Status != "error" || denied.Error == nil || *denied.Error != (BatchCallError{Code: "permission_denied", Message: "no access"}) {
		t.Fatalf("denied = %+v (error %+v)", denied, denied.Error)
	}
	if ok.Status != "ok" {
		t.Fatalf("ok = %+v", ok)
	}
}

func TestBatchCall_InvalidEntriesFailAloneWithInvalidRequest(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", echoReply)

	cases := []struct {
		name  string
		entry map[string]any
	}{
		{"unknown tool", map[string]any{"tool": "no_such_tool"}},
		{"empty tool", map[string]any{"tool": ""}},
		{"nested batch", map[string]any{"tool": "batch_call", "arguments": map[string]any{"calls": []any{}}}},
		{"fan-out of a mutating tool", map[string]any{"tool": "file_write", "device_ids": []string{"a"}, "arguments": map[string]any{"path": "/x", "content_base64": ""}}},
		{"fan-out of file_upload", map[string]any{"tool": "file_upload", "device_ids": []string{"a"}, "arguments": map[string]any{"path": "/x", "upload_id": "u"}}},
		{"fan-out of archive_upload", map[string]any{"tool": "archive_upload", "device_ids": []string{"a"}, "arguments": map[string]any{"destination": "/x", "upload_id": "u"}}},
		{"device_ids with arguments.device_id", map[string]any{"tool": "docker_ps", "device_ids": []string{"a"}, "arguments": map[string]any{"device_id": "a"}}},
		{"device_ids with all_devices", map[string]any{"tool": "docker_ps", "device_ids": []string{"a"}, "all_devices": true}},
		{"empty device_ids", map[string]any{"tool": "docker_ps", "device_ids": []string{}}},
		{"empty device id element", map[string]any{"tool": "docker_ps", "device_ids": []string{""}}},
		{"repeated device id", map[string]any{"tool": "docker_ps", "device_ids": []string{"a", "a"}}},
		{"input schema violation", map[string]any{"tool": "docker_ps", "arguments": map[string]any{"device_id": "a", "limit": "ten"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, res := e.batch(map[string]any{"calls": []any{
				tc.entry,
				map[string]any{"id": "good", "tool": "docker_ps", "arguments": map[string]any{"device_id": "a"}},
			}})
			if res.IsError {
				t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
			}
			if len(out.Results) != 2 {
				t.Fatalf("results = %+v, want 2", out.Results)
			}
			bad, good := out.Results[0], out.Results[1]
			if bad.Status != "error" || bad.Error == nil || bad.Error.Code != "invalid_request" || bad.Result != nil {
				t.Fatalf("bad = %+v (error %+v)", bad, bad.Error)
			}
			if good.ID != "good" || good.Status != "ok" {
				t.Fatalf("good = %+v", good)
			}
		})
	}
}

func TestBatchCall_RejectsInvalidBatchesWithoutDispatching(t *testing.T) {
	e := newBatchEnv(t)
	d := e.addDevice("a", echoReply)

	entries := make([]any, maxBatchEntries+1)
	for i := range entries {
		entries[i] = map[string]any{"tool": "docker_ps", "arguments": map[string]any{"device_id": "a"}}
	}
	manyDevices := make([]string, maxBatchCalls+1)
	for i := range manyDevices {
		manyDevices[i] = fmt.Sprintf("d%d", i)
	}
	psA := map[string]any{"tool": "docker_ps", "arguments": map[string]any{"device_id": "a"}}

	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"no calls", map[string]any{"calls": []any{}}, "calls must contain at least 1 entry"},
		{"too many entries", map[string]any{"calls": entries}, "calls must contain at most 100 entries (got 101)"},
		{"too many expanded calls", map[string]any{"calls": []any{map[string]any{"tool": "docker_ps", "device_ids": manyDevices}}}, "batch expands to 301 calls, exceeding the limit of 300"},
		{"duplicate id", map[string]any{"calls": []any{
			map[string]any{"id": "x", "tool": "docker_ps", "arguments": map[string]any{"device_id": "a"}},
			map[string]any{"id": "x", "tool": "docker_ps", "arguments": map[string]any{"device_id": "a"}},
		}}, `duplicate id "x"`},
		{"negative timeout", map[string]any{"call_timeout_ms": -5, "calls": []any{psA}}, "call_timeout_ms must not be negative (got -5)"},
		{"overflowing timeout", map[string]any{"call_timeout_ms": 9223372036855, "calls": []any{psA}}, "call_timeout_ms must be at most 86400000 (got 9223372036855)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, res := e.batch(tc.args)
			if got := errorText(t, res); got != tc.want {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
		})
	}
	if n := d.callCount(proto.MethodReadQuery); n != 0 {
		t.Fatalf("rejected batches dispatched %d read.query calls, want 0", n)
	}
}

func TestBatchCall_CommandExecFanOutRunsOncePerDevice(t *testing.T) {
	e := newBatchEnv(t)
	a := e.addDevice("a", echoReply)
	b := e.addDevice("b", echoReply)
	c := e.addDevice("c", echoReply)

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"tool": "command_exec", "arguments": map[string]any{"command": "true", "kill_on_timeout": false}, "device_ids": []string{"a", "b"}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 2 || out.Results[0].Status != "ok" || out.Results[1].Status != "ok" {
		t.Fatalf("results = %+v", out.Results)
	}
	for _, tc := range []struct {
		name string
		d    *batchFakeDevice
		want int
	}{{"a", a, 1}, {"b", b, 1}, {"c", c, 0}} {
		if n := tc.d.callCount(proto.MethodCommandExec); n != tc.want {
			t.Fatalf("device %s command.exec calls = %d, want %d", tc.name, n, tc.want)
		}
	}
}

func TestBatchCall_ListsAlongsideEveryExistingTool(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var got []string
	for _, tool := range tools.Tools {
		got = append(got, tool.Name)
	}
	want := []string{
		"devices_list", "device_ping", "device_update_check", "host_overview", "process_snapshot", "screen_capture", "window_list", "window_focus", "keyboard_send", "mouse_click", "dns_lookup", "tcp_probe", "http_probe", "listening_ports", "command_exec", "command_read",
		"process_start", "process_read", "process_write", "process_wait", "process_terminate", "process_list", "host_processes",
		"execution_list", "execution_get", "execution_wait",
		"file_read", "file_stat", "file_list", "file_write", "file_upload", "file_download", "directory_download", "archive_upload", "file_move", "file_delete", "directory_create",
		"file_search", "content_grep",
		"git_status", "git_diff", "git_log", "github_repo", "github_issue", "github_pull_request",
		"docker_ps", "docker_inspect", "docker_logs", "docker_stats", "docker_compose_ls", "systemd_status", "systemd_units", "systemd_timers", "journal_query", "scheduled_tasks",
		"tmux_sessions", "tmux_panes", "tmux_capture", "tmux_wait", "tmux_send", "tmux_new_session", "tmux_kill_session",
		"batch_call",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("tools = %v, want %v", got, want)
	}
}

func TestBatchProtoCodesMatchesMessageGo(t *testing.T) {
	src, err := os.ReadFile("../internal/proto/message.go")
	if err != nil {
		t.Fatalf("read message.go: %v", err)
	}
	declared := regexp.MustCompile(`(?m)^\s+Err\w+\s+= "([a-z_]+)"`).FindAllStringSubmatch(string(src), -1)
	var want []string
	for _, m := range declared {
		want = append(want, m[1])
	}
	got := slices.Clone(batchProtoCodes)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("batchProtoCodes = %v, proto declares %v", got, want)
	}
}

func TestClassifyToolError_RecognizesChecksumMismatch(t *testing.T) {
	res := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "checksum_mismatch: expected sha256 aa, got bb"}}}

	code, message := classifyToolError(res)

	if code != proto.ErrChecksumMismatch || message != "expected sha256 aa, got bb" {
		t.Fatalf("classifyToolError = (%q, %q), want (%q, %q)", code, message, proto.ErrChecksumMismatch, "expected sha256 aa, got bb")
	}
}
