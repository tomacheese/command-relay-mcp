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

var networkToolCases = []struct {
	tool       string
	args       map[string]any
	method     string
	wantParams string
	result     any
}{
	{
		tool: "dns_lookup", args: map[string]any{"name": "example.test", "timeout_ms": 250},
		method: proto.MethodNetworkDNSLookup, wantParams: `{"name":"example.test","timeout_ms":250}`,
		result: proto.DNSLookupResult{Name: "example.test", OK: true, Addresses: []string{"10.0.0.1"}, DurationMS: 3},
	},
	{
		tool: "tcp_probe", args: map[string]any{"host": "db.test", "port": 5432},
		method: proto.MethodNetworkTCPProbe, wantParams: `{"host":"db.test","port":5432}`,
		result: proto.TCPProbeResult{Host: "db.test", Port: 5432, DurationMS: 7, Error: &proto.ProbeError{Kind: proto.ProbeErrRefused, Message: "connection refused"}},
	},
	{
		tool: "http_probe", args: map[string]any{"url": "https://example.test/health"},
		method: proto.MethodNetworkHTTPProbe, wantParams: `{"url":"https://example.test/health"}`,
		result: proto.HTTPProbeResult{URL: "https://example.test/health", OK: true, StatusCode: intPtr(301), DurationMS: 12, RedirectTarget: "https://example.test/"},
	},
	{
		tool: "listening_ports", args: map[string]any{},
		method: proto.MethodNetworkListeningPorts, wantParams: `{}`,
		result: proto.ListeningPortsResult{Ports: []proto.ListeningPort{{Protocol: "tcp", LocalAddress: "0.0.0.0", Port: 22, PID: intPtr(1), Process: "sshd"}}, ProcessInfoIncomplete: true},
	},
}

func intPtr(v int) *int { return &v }

func networkReply(t *testing.T, method string, result any, seen *[]string, mu *sync.Mutex) batchReply {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		if req.Method != method {
			return nil, nil, false
		}
		mu.Lock()
		*seen = append(*seen, string(req.Params))
		mu.Unlock()
		return raw, nil, true
	}
}

func TestNetworkToolsForwardParamsAndReturnTypedResults(t *testing.T) {
	for _, c := range networkToolCases {
		t.Run(c.tool, func(t *testing.T) {
			var (
				mu   sync.Mutex
				seen []string
			)
			e := newBatchEnv(t)
			e.addDevice("d1", networkReply(t, c.method, c.result, &seen, &mu))
			args := map[string]any{"device_id": "d1"}
			for k, v := range c.args {
				args[k] = v
			}
			res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: c.tool, Arguments: args})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if res.IsError {
				t.Fatalf("tool error: %s", errorText(t, res))
			}
			want, _ := json.Marshal(c.result)
			var wantAny, gotAny any
			_ = json.Unmarshal(want, &wantAny)
			if err := unmarshalStructured(res.StructuredContent, &gotAny); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if !reflect.DeepEqual(gotAny, wantAny) {
				t.Fatalf("result = %v, want %v", gotAny, wantAny)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != 1 || seen[0] != c.wantParams {
				t.Fatalf("Agent received %v, want [%s]", seen, c.wantParams)
			}
		})
	}
}

func TestNetworkToolsAreReadOnly(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	found := map[string]bool{}
	for _, tool := range tools.Tools {
		for _, c := range networkToolCases {
			if tool.Name != c.tool {
				continue
			}
			found[c.tool] = true
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("%s annotations = %+v, want ReadOnlyHint", c.tool, tool.Annotations)
			}
		}
	}
	for _, c := range networkToolCases {
		if !found[c.tool] {
			t.Errorf("%s is not listed", c.tool)
		}
	}
}

func TestNetworkToolSurfacesAgentInvalidRequest(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("d1", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "port must be between 1 and 65535, got 0"}, true
	})
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "tcp_probe", Arguments: map[string]any{"device_id": "d1", "host": "a", "port": 0}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if text := errorText(t, res); !strings.Contains(text, "invalid_request") || !strings.Contains(text, "port must be between 1 and 65535, got 0") {
		t.Fatalf("error text = %q", text)
	}
}

func TestBatchCallFansOutNetworkProbe(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)
	reply := networkReply(t, proto.MethodNetworkDNSLookup, proto.DNSLookupResult{Name: "x.test", OK: true, Addresses: []string{"1.1.1.1"}}, &seen, &mu)
	e := newBatchEnv(t)
	e.addDevice("a", reply)
	e.addDevice("b", reply)

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"tool": "dns_lookup", "device_ids": []string{"a", "b"}, "arguments": map[string]any{"name": "x.test"}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 2 {
		t.Fatalf("results = %+v, want 2", out.Results)
	}
	for _, item := range out.Results {
		var got proto.DNSLookupResult
		if err := unmarshalStructured(item.Result, &got); err != nil || item.Status != "ok" || len(got.Addresses) != 1 {
			t.Fatalf("item = %+v (unmarshal error %v)", item, err)
		}
	}
}
