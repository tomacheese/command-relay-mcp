package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerUpdateTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "device_update_check",
		Description: "Ask one device's Agent to run its auto-update check now instead of waiting for the next interval. " +
			"Returns started=true when a check was queued, or started=false when one is already running or queued. " +
			"The check is the Agent's normal one: if a newer release is found it is verified and installed, and the Agent restarts, exactly as in the periodic path. " +
			"The outcome is not returned here; watch the device's update status in devices_list (pending, then up_to_date or failed). " +
			"Fails with unsupported when auto-update is disabled on the device.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDParams) (*mcp.CallToolResult, proto.UpdateCheckResult, error) {
		raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodUpdateCheck, struct{}{})
		if err != nil {
			return nil, proto.UpdateCheckResult{}, err
		}
		var out proto.UpdateCheckResult
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, proto.UpdateCheckResult{}, err
		}
		return nil, out, nil
	})
}
