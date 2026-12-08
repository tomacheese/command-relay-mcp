//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestQueryScheduledTasksIsUnsupportedOutsideWindows(t *testing.T) {
	h := NewReadQueryHandlers()
	h.runCommand = func(context.Context, readQueryCommand) (ReadQueryResult, *proto.RPCError) {
		t.Fatal("scheduled_tasks must not run a host command")
		return ReadQueryResult{}, nil
	}
	_, rpcErr := h.Query(context.Background(), json.RawMessage(`{"operation":"scheduled_tasks"}`))
	if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || rpcErr.Message != "scheduled tasks are only available on Windows" {
		t.Fatalf("error = %+v, want unsupported on non-Windows", rpcErr)
	}
}
