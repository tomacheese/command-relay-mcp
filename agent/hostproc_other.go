//go:build !windows

package agent

import (
	"context"

	"command-relay-mcp/internal/proto"
)

func listHostProcesses(ctx context.Context, name string, limit int) (HostProcessesResult, *proto.RPCError) {
	return HostProcessesResult{}, &proto.RPCError{Code: proto.ErrUnsupported, Message: "host_processes is only available on a Windows Agent"}
}
