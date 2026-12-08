//go:build !windows && !linux

package agent

import (
	"runtime"

	"command-relay-mcp/internal/proto"
)

func platformHostOverview() (proto.HostOverviewResult, *proto.RPCError) {
	return proto.HostOverviewResult{}, &proto.RPCError{
		Code:    proto.ErrUnsupported,
		Message: "host_overview is not implemented on " + runtime.GOOS,
	}
}
