package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"command-relay-mcp/internal/proto"
)

// collectProcesses is a seam so tests can replace the OS-specific collector.
var collectProcesses = platformProcesses

// ProcessSnapshot implements process.snapshot: a read-only listing of every
// process visible to the Agent's user, filtered, sorted and bounded.
func (h *HostHandlers) ProcessSnapshot(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var params proto.ProcessSnapshotParams
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "invalid process.snapshot params: " + err.Error()}
		}
	}
	limit, rpcErr := validateSnapshotParams(params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	procs, err := collectProcesses(ctx)
	if err != nil {
		var rpc *proto.RPCError
		if errors.As(err, &rpc) {
			return nil, rpc
		}
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: "list processes: " + err.Error()}
	}
	return buildProcessSnapshot(procs, params, limit), nil
}
