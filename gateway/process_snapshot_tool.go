package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProcessSnapshotToolParams are the process_snapshot arguments. The Agent
// validates them and applies the defaults.
type ProcessSnapshotToolParams struct {
	DeviceID string `json:"device_id"`
	Filter   string `json:"filter,omitempty"`
	Sort     string `json:"sort,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

func registerProcessSnapshotTool(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "process_snapshot",
		Description: "List the processes actually running on one device, including ones the Agent did not start (process_list shows only those the Agent tracks), instead of running ps through command_exec. " +
			"Each process has pid, ppid, name, user, command (the command line, cut to 512 bytes; command_truncated says so), cpu_seconds (cumulative user plus system time), cpu_percent, rss_bytes and elapsed_seconds. " +
			"cpu_percent is the lifetime average (cpu_seconds divided by elapsed_seconds, like ps %cpu, and above 100 on several cores), not the current rate; take two snapshots and compare cpu_seconds for that. " +
			"filter is a case-insensitive substring of the command line (of the name when the process has no command line) and sees the first 32 KiB of it; sort is pid (default, ascending), cpu, memory or elapsed (descending); limit is 1 to 1000 (default 100). " +
			"The result has matched_count (visible processes that passed the filter, before limit), truncated (true when limit cut the list) and unreadable_count (visible processes whose command line could not be read, counted before the filter). " +
			"Fields the platform cannot provide are omitted, not zero-filled. Only processes visible to the Agent's user are listed, so there is no host-wide total. " +
			"Read-only: it never signals or otherwise touches a process. Command lines can contain secrets passed as arguments; it is not an access-control boundary, and the audit log records only the device. " +
			"Implemented for Linux and Windows Agents (Windows: user is DOMAIN\\name, command lines need Windows 8.1 or later, and a process the account cannot open is listed by name only); other Agents return unsupported. " +
			"An Agent that predates this tool answers invalid_request: unknown method: process.snapshot.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ProcessSnapshotToolParams) (*mcp.CallToolResult, proto.ProcessSnapshotResult, error) {
		raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodProcessSnapshot, proto.ProcessSnapshotParams{Filter: in.Filter, Sort: in.Sort, Limit: in.Limit})
		if err != nil {
			return nil, proto.ProcessSnapshotResult{}, err
		}
		var out proto.ProcessSnapshotResult
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, proto.ProcessSnapshotResult{}, err
		}
		return nil, out, nil
	})
}
