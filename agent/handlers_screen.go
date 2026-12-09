package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"command-relay-mcp/internal/proto"
)

// captureScreen is a seam so tests can replace the OS-specific capture.
var captureScreen = platformCaptureScreen

// ScreenCapture implements screen.capture: a read-only screenshot of one
// monitor of the interactive desktop.
func (h *HostHandlers) ScreenCapture(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var params proto.ScreenCaptureParams
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "invalid screen.capture params: " + err.Error()}
		}
	}
	p, rpcErr := normalizeScreenParams(params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	res, err := captureScreen(ctx, p)
	if err != nil {
		var rpc *proto.RPCError
		if errors.As(err, &rpc) {
			return nil, rpc
		}
		return nil, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: err.Error()}
	}
	return res, nil
}
