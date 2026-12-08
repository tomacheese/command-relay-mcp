//go:build !windows && !linux

package agent

import (
	"runtime"

	"command-relay-mcp/internal/proto"
)

func platformListeningPorts() (proto.ListeningPortsResult, *proto.RPCError) {
	return proto.ListeningPortsResult{}, &proto.RPCError{
		Code:    proto.ErrUnsupported,
		Message: "listening_ports is not implemented on " + runtime.GOOS,
	}
}
