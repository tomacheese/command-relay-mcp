package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPServer_JournalQuerySchemaExposesWindowsFilters(t *testing.T) {
	reg := NewRegistry()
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

	var journal *mcp.Tool
	for _, tool := range tools.Tools {
		if tool.Name == "journal_query" {
			journal = tool
		}
	}
	if journal == nil {
		t.Fatal("journal_query is not listed")
	}
	schemaJSON, err := json.Marshal(journal.InputSchema)
	if err != nil {
		t.Fatalf("marshal input schema: %v", err)
	}
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		t.Fatalf("unmarshal input schema: %v", err)
	}
	if !slices.Contains(schema.Required, "device_id") || slices.Contains(schema.Required, "unit") {
		t.Errorf("required = %v, want device_id but not unit", schema.Required)
	}
	for _, name := range []string{"unit", "level", "channel", "cursor", "order"} {
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("properties lack %q", name)
		}
	}
	if strings.Contains(journal.Description, "unsupported on a Windows Agent") {
		t.Errorf("description still says cursor and order are unsupported on Windows: %q", journal.Description)
	}
	for _, stale := range []string{"requires unit", "reads one user systemd unit", "level and channel are Windows only"} {
		if strings.Contains(journal.Description, stale) {
			t.Errorf("description still contains %q: %q", stale, journal.Description)
		}
	}
	if !strings.Contains(journal.Description, "channel is Windows only") {
		t.Errorf("description does not say channel is Windows only: %q", journal.Description)
	}
}

func TestMCPServer_DockerStatsAndComposeLSAreReadOnlyAndForwardTypedParams(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	ctx, session := connectMCP(t, reg)

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	readOnly := map[string]bool{}
	for _, tool := range tools.Tools {
		readOnly[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	}
	for _, name := range []string{"docker_stats", "docker_compose_ls"} {
		if got, ok := readOnly[name]; !ok || !got {
			t.Errorf("%s registered=%v read-only=%v, want both true", name, ok, got)
		}
	}

	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"docker_stats", map[string]any{"device_id": "pine", "limit": 7}, `{"operation":"docker_stats","limit":7}`},
		{"docker_compose_ls", map[string]any{"device_id": "pine"}, `{"operation":"docker_compose_ls"}`},
	} {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil || res.IsError {
			t.Fatalf("%s: err=%v res=%+v", tc.tool, err, res)
		}
		if d.lastReadQueryParams != tc.want {
			t.Errorf("%s forwarded %s, want %s", tc.tool, d.lastReadQueryParams, tc.want)
		}
	}
}
