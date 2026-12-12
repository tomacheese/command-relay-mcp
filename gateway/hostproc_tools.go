package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type HostProcessesToolParams struct {
	DeviceID string `json:"device_id"`
	Name     string `json:"name,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

func registerHostProcessTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "host_processes",
		Description: "List every process on a Windows device, not only the ones its Agent started (process_list does that). " +
			"Each entry has pid, parent_pid, name, threads, working_set_bytes, private_bytes, cpu_user_ms, cpu_kernel_ms and started_at. " +
			"path, owner and command_line appear only when the Agent could obtain them: an Agent running as a standard user gets owner and command_line for its own processes only (path is available for most processes), and one installed with --account user sees that user's processes in full. " +
			"command_line is cut at 2048 bytes (command_line_truncated), and command lines can contain secrets passed as arguments. " +
			"name is a case-insensitive substring of the image name. limit is 1 to 500 (default 100); results are ordered by pid, total_matched counts all matches and truncated reports a cut result. There is no paging: narrow name instead. " +
			"The result is a point-in-time snapshot. Fails with unsupported on a Linux Agent, and with invalid_request (unknown method) on an Agent that predates this tool.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in HostProcessesToolParams) (*mcp.CallToolResult, agent.HostProcessesResult, error) {
		raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodHostProcesses, agent.HostProcessesParams{Name: in.Name, Limit: in.Limit})
		if err != nil {
			return nil, agent.HostProcessesResult{}, err
		}
		var out agent.HostProcessesResult
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, agent.HostProcessesResult{}, err
		}
		return nil, out, nil
	})
}
