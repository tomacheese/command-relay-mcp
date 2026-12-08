package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerHostTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "host_overview",
		Description: "Return one device's OS name and version, uptime, physical memory and the free/total space of its local fixed drives in a single call, instead of several command_exec reads. " +
			"Read-only. Fields the platform cannot provide are omitted, not zero-filled. " +
			"Currently implemented for Windows Agents only; other Agents return unsupported. " +
			"uptime_seconds is GetTickCount64: it includes time spent asleep or hibernating, does not reset on a Fast Startup shutdown, and resets on a restart. " +
			"disks lists lettered fixed drives only (no network or removable drives); free_bytes is the space available to the Agent's user.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDParams) (*mcp.CallToolResult, proto.HostOverviewResult, error) {
		raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodHostOverview, struct{}{})
		if err != nil {
			return nil, proto.HostOverviewResult{}, err
		}
		var out proto.HostOverviewResult
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, proto.HostOverviewResult{}, err
		}
		return nil, out, nil
	})
}
