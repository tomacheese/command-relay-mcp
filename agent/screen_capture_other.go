//go:build !windows

package agent

import (
	"context"
	"runtime"

	"command-relay-mcp/internal/proto"
)

// ScreenCaptureIsLocalSystem is always false: LocalSystem is a Windows account.
func ScreenCaptureIsLocalSystem() bool { return false }

// ScreenCaptureUnavailableReason says why screen.capture cannot work in this
// process, or returns "" when it can.
func ScreenCaptureUnavailableReason() string {
	return "screen_capture is not available on " + runtime.GOOS
}

func platformCaptureScreen(ctx context.Context, p screenParams) (proto.ScreenCaptureResult, error) {
	return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrUnsupported, Message: ScreenCaptureUnavailableReason()}
}
