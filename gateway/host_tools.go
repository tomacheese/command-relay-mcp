package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const hostOverviewDescription = "Return a one-call health snapshot of one device: os and arch, hostname, uptime_seconds, load_average (one, five, fifteen), " +
	"memory (total_bytes, available_bytes), filesystems (mount_point, fs_type, total_bytes, free_bytes) and whether docker and tmux are available. " +
	"Values are read from the operating system directly; no command is run. " +
	"A value the platform cannot provide is omitted, never zero-filled: Windows has no load_average, and available_bytes is omitted when only the total is known. " +
	"free_bytes is the space available to an unprivileged user, the figure df shows as Avail. " +
	"filesystems lists mounted storage filesystems (kernel pseudo filesystems and squashfs images are left out, and bind mounts of one device appear once); tmpfs and overlay are included, so filter on fs_type if unwanted. " +
	"filesystems_incomplete is true when a mount, typically a dead network share, did not answer within 5 seconds and is missing from the list. " +
	"Read-only. An Agent that predates this tool answers invalid_request: unknown method: host.overview."

func registerHostTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{Name: "host_overview", Description: hostOverviewDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in DeviceIDParams) (*mcp.CallToolResult, agent.HostOverviewResult, error) {
			raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodHostOverview, struct{}{})
			if err != nil {
				return nil, agent.HostOverviewResult{}, err
			}
			var out agent.HostOverviewResult
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, agent.HostOverviewResult{}, err
			}
			return nil, out, nil
		})
}
