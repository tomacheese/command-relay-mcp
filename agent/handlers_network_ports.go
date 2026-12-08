package agent

import (
	"context"
	"encoding/json"

	"command-relay-mcp/internal/proto"
)

// collectListeningPorts is the OS-specific collector; tests replace it.
var collectListeningPorts = platformListeningPorts

// ListeningPorts implements network.listening_ports. It takes no parameters
// and reads the OS socket tables directly without running a process.
func (h *NetworkHandlers) ListeningPorts(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	result, rpcErr := collectListeningPorts()
	if rpcErr != nil {
		return nil, rpcErr
	}
	if result.Ports == nil {
		result.Ports = []proto.ListeningPort{}
	}
	result.Ports, result.Truncated = sortAndCap(result.Ports, listeningPortsCap)
	return result, nil
}
