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
		Description: "Return one device's health snapshot in a single call, instead of several command_exec reads: os, arch, os_name, os_version, hostname, uptime_seconds, load_average (one, five, fifteen), " +
			"memory (total_bytes, available_bytes), disks (path, fs_type, total_bytes, free_bytes) and whether docker and tmux are on the Agent's PATH. " +
			"Read-only; values are read from the operating system directly and no command is run. " +
			"Fields the platform cannot provide are omitted, not zero-filled. " +
			"Implemented for Linux and Windows Agents; other Agents return unsupported. An Agent that predates this tool answers invalid_request: unknown method: host.overview. " +
			"free_bytes is the space available to the Agent's user. " +
			"On Linux, os_name and os_version come from /etc/os-release (NAME and VERSION_ID), and disks lists mounted storage filesystems by mount point: kernel pseudo filesystems and squashfs images are left out, bind mounts of one device appear once, and tmpfs and overlay are included, so filter on fs_type if unwanted. " +
			"disks_incomplete is true when a mount, typically a dead network share, did not answer within 5 seconds and is missing from disks. " +
			"On Windows there is no load_average; uptime_seconds is GetTickCount64, which includes time spent asleep or hibernating, does not reset on a Fast Startup shutdown, and resets on a restart; disks lists lettered fixed drives only (no network or removable drives) and has no fs_type; tmux is always false.",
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
