//go:build windows

package agent

import (
	"context"
	"errors"
	"testing"

	"command-relay-mcp/internal/proto"
)

// CI runs as an ordinary user, never LocalSystem, so the capture must refuse
// before it touches any session API or starts a helper.
func TestPlatformCaptureScreenRefusesWhenNotLocalSystem(t *testing.T) {
	if isLocalSystem() {
		t.Skip("running as LocalSystem")
	}
	if got := ScreenCaptureUnavailableReason(); got != "not running as LocalSystem" {
		t.Fatalf("reason = %q", got)
	}
	_, err := platformCaptureScreen(context.Background(), screenParams{Monitor: "primary", MaxWidth: 1920, Format: "jpeg", Quality: 80})
	var rpc *proto.RPCError
	if !errors.As(err, &rpc) || rpc.Code != proto.ErrUnsupported || rpc.Message != "not running as LocalSystem" {
		t.Fatalf("err = %v, want unsupported: not running as LocalSystem", err)
	}
}

func TestEnumerateMonitorsReportsAPrimaryWhenItSucceeds(t *testing.T) {
	monitors, err := enumerateMonitors()
	if err != nil {
		t.Skipf("no display on this runner: %v", err)
	}
	for _, m := range monitors {
		if m.Primary {
			return
		}
	}
	t.Fatalf("no primary monitor in %+v", monitors)
}
