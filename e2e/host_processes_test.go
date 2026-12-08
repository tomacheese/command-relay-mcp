package e2e

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"

	"command-relay-mcp/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHostProcessesUnsupportedOnNonWindowsAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("covered by TestHostProcessesListsAgentProcessOnWindows")
	}
	h := newHarness(t)
	res, err := h.mcpClient.CallTool(context.Background(), &mcp.CallToolParams{Name: "host_processes", Arguments: map[string]any{"device_id": "e2e-device"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("want a tool error, got %+v", res)
	}
	var msg string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			msg += tc.Text
		}
	}
	if want := "unsupported: host_processes is only available on a Windows Agent"; !strings.Contains(msg, want) {
		t.Fatalf("error = %q, want it to contain %q", msg, want)
	}
}

func TestHostProcessesListsAgentProcessOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("host_processes is unsupported on non-Windows Agents")
	}
	h := newHarness(t)
	var out agent.HostProcessesResult
	h.callTool(t, "host_processes", map[string]any{"device_id": "e2e-device", "name": "e2e.test", "limit": 500}, &out)
	for _, p := range out.Processes {
		if p.PID == os.Getpid() {
			return
		}
	}
	t.Fatalf("own pid %d not found among %d processes (total_matched=%d)", os.Getpid(), len(out.Processes), out.TotalMatched)
}
