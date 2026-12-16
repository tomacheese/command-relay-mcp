//go:build !windows

package e2e

import (
	"context"
	"runtime"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The real Agent handlers answer unsupported on a non-Windows host; the test
// proves the whole path (Gateway validation, dispatch, typed error) and that
// the Agent validates again.
func TestE2E_GUIInputToolsAreUnsupportedOnANonWindowsAgent(t *testing.T) {
	h := newHarness(t)
	want := "unsupported: window and input tools are not available on " + runtime.GOOS
	calls := map[string]map[string]any{
		"window_list":   {},
		"window_focus":  {"window": 5},
		"keyboard_send": {"window": 5, "steps": []any{map[string]any{"text": "a"}}},
		"mouse_click":   {"window": 5, "x": 1, "y": 1},
	}
	for tool, args := range calls {
		args["device_id"] = "e2e-device"
		res, err := h.mcpClient.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: CallTool: %v", tool, err)
		}
		if !res.IsError {
			t.Fatalf("%s: expected an error, got %+v", tool, res.StructuredContent)
		}
		if got := res.Content[0].(*mcp.TextContent).Text; got != want {
			t.Errorf("%s: error = %q, want %q", tool, got, want)
		}
	}
}

func TestE2E_GUIInputToolsRejectInvalidArgumentsBeforeTheAgent(t *testing.T) {
	h := newHarness(t)
	res, err := h.mcpClient.CallTool(context.Background(), &mcp.CallToolParams{Name: "keyboard_send", Arguments: map[string]any{
		"device_id": "e2e-device", "window": 5, "steps": []any{map[string]any{"key": "Meta+A"}},
	}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if got, want := res.Content[0].(*mcp.TextContent).Text, `invalid_request: step 0: unknown key "Meta" in key chord "Meta+A"`; !res.IsError || got != want {
		t.Fatalf("error = %q (IsError %v), want %q", got, res.IsError, want)
	}
}
