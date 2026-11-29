//go:build !windows

package agent

import (
	"context"

	"command-relay-mcp/internal/proto"
)

// platformQuery lets a platform replace operations whose Linux
// implementation shells out to a tool that does not exist there. Nothing
// is replaced outside Windows.
func (h *ReadQueryHandlers) platformQuery(ctx context.Context, p ReadQueryParams) (any, *proto.RPCError, bool) {
	return nil, nil, false
}
