//go:build !windows

package agent

import (
	"context"

	"command-relay-mcp/internal/proto"
)

// platformQuery lets a platform replace operations whose Linux
// implementation shells out to a tool that does not exist there. Outside
// Windows only scheduled_tasks is intercepted, to answer unsupported.
func (h *ReadQueryHandlers) platformQuery(ctx context.Context, p ReadQueryParams) (any, *proto.RPCError, bool) {
	if p.Operation == readQueryScheduledTasks {
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "scheduled tasks are only available on Windows"}, true
	}
	return nil, nil, false
}

// ServiceEnumerationUnavailableReason is always empty: only a Windows Agent
// can lack the right to enumerate services.
func ServiceEnumerationUnavailableReason() string { return "" }
