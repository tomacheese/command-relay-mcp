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
