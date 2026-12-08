//go:build !windows && !linux

package agent

import (
	"context"
	"runtime"

	"command-relay-mcp/internal/proto"
)

func platformProcesses(ctx context.Context) ([]snapshotProcess, error) {
	return nil, &proto.RPCError{
		Code:    proto.ErrUnsupported,
		Message: "process_snapshot is not implemented on " + runtime.GOOS,
	}
}
