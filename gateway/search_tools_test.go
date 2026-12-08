package gateway

import (
	"encoding/json"
	"sync"
	"testing"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// searchReply records the params of the last search request and answers with
// canned results.
type searchReply struct {
	mu     sync.Mutex
	params map[string]json.RawMessage
}

func (s *searchReply) reply(_ string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
	s.mu.Lock()
	s.params[req.Method] = req.Params
	s.mu.Unlock()
	switch req.Method {
	case proto.MethodFileSearch:
		return json.RawMessage(`{"matches":[{"path":"/r/a.go","size":3,"mod_time":"2026-01-02T03:04:05Z"}],"truncated":true,"truncated_by":"max_results"}`), nil, true
	case proto.MethodContentGrep:
		return json.RawMessage(`{"backend":"builtin","matches":[{"path":"/r/a.go","line":7,"text":"needle","text_truncated":false}],"truncated":false,"truncated_by":"","files_scanned":2,"bytes_scanned":40}`), nil, true
	}
	return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "unexpected method " + req.Method}, true
}

func (s *searchReply) lastParams(method string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.params[method])
}

func TestSearchTools_AreReadOnlyAndListed(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	found := map[string]bool{}
	for _, tool := range tools.Tools {
		if tool.Name == "file_search" || tool.Name == "content_grep" {
			found[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		}
	}
	if len(found) != 2 || !found["file_search"] || !found["content_grep"] {
		t.Fatalf("read-only annotations = %v, want both tools listed and read-only", found)
	}
}

func TestFileSearchTool_RoutesTypedParamsAndReturnsResult(t *testing.T) {
	e := newBatchEnv(t)
	s := &searchReply{params: map[string]json.RawMessage{}}
	e.addDevice("a", s.reply)

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "file_search", Arguments: map[string]any{
		"device_id": "a", "root": "/r", "name_pattern": "*.go", "max_results": 5,
	}})
	if err != nil || res.IsError {
		t.Fatalf("file_search: err=%v res=%+v", err, res)
	}
	if got, want := s.lastParams(proto.MethodFileSearch), `{"root":"/r","name_pattern":"*.go","max_results":5}`; got != want {
		t.Fatalf("agent params = %s, want %s", got, want)
	}
	var out agent.FileSearchResult
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Matches) != 1 || out.Matches[0].Path != "/r/a.go" || !out.Truncated || out.TruncatedBy != "max_results" {
		t.Fatalf("result = %+v", out)
	}
}

func TestContentGrepTool_RoutesTypedParamsAndReturnsResult(t *testing.T) {
	e := newBatchEnv(t)
	s := &searchReply{params: map[string]json.RawMessage{}}
	e.addDevice("a", s.reply)

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "content_grep", Arguments: map[string]any{
		"device_id": "a", "root": "/r", "pattern": "needle", "glob": "*.go", "backend": "builtin",
		"max_matches": 3, "max_bytes_scanned": 1000,
	}})
	if err != nil || res.IsError {
		t.Fatalf("content_grep: err=%v res=%+v", err, res)
	}
	want := `{"root":"/r","pattern":"needle","glob":"*.go","backend":"builtin","max_matches":3,"max_bytes_scanned":1000}`
	if got := s.lastParams(proto.MethodContentGrep); got != want {
		t.Fatalf("agent params = %s, want %s", got, want)
	}
	var out agent.ContentGrepResult
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	if out.Backend != "builtin" || len(out.Matches) != 1 || out.Matches[0].Line != 7 || out.BytesScanned != 40 {
		t.Fatalf("result = %+v", out)
	}
}

func TestContentGrepTool_OmittedOptionalParamsAreNotSent(t *testing.T) {
	e := newBatchEnv(t)
	s := &searchReply{params: map[string]json.RawMessage{}}
	e.addDevice("a", s.reply)

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "content_grep", Arguments: map[string]any{
		"device_id": "a", "root": "/r", "pattern": "needle",
	}})
	if err != nil || res.IsError {
		t.Fatalf("content_grep: err=%v res=%+v", err, res)
	}
	if got, want := s.lastParams(proto.MethodContentGrep), `{"root":"/r","pattern":"needle"}`; got != want {
		t.Fatalf("agent params = %s, want %s (omitted limits must stay omitted so the Agent applies its defaults)", got, want)
	}
}

func TestBatchCall_AcceptsSearchToolsAsReadOnlyFanOut(t *testing.T) {
	e := newBatchEnv(t)
	s := &searchReply{params: map[string]json.RawMessage{}}
	e.addDevice("a", s.reply)
	e.addDevice("b", s.reply)

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"tool": "file_search", "device_ids": []string{"a", "b"}, "arguments": map[string]any{"root": "/r", "name_pattern": "*.go"}},
		map[string]any{"tool": "content_grep", "device_ids": []string{"a", "b"}, "arguments": map[string]any{"root": "/r", "pattern": "needle"}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 4 {
		t.Fatalf("results = %+v, want 4", out.Results)
	}
	for _, item := range out.Results {
		if item.Status != "ok" {
			t.Fatalf("item = %+v (error %+v), want ok: search tools are read-only so fan-out is allowed", item, item.Error)
		}
	}
}
