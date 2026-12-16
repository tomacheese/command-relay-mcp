//go:build windows

package agent

import (
	"context"
	"errors"
	"testing"

	"command-relay-mcp/internal/proto"
)

// CI runs as an ordinary user, never LocalSystem, so the capture takes the
// resident helper path and must never start a capture process itself.
func TestPlatformCaptureScreenForAUserAccountNeedsTheResidentHelper(t *testing.T) {
	if isLocalSystem() {
		t.Skip("running as LocalSystem")
	}
	oldKey, oldValue := screenRunKeyPath, screenRunValue
	defer func() { screenRunKeyPath, screenRunValue = oldKey, oldValue }()
	screenRunKeyPath = `Software\CommandRelayMcpTest\NoSuchKey`

	if got, want := ScreenCaptureUnavailableReason(), "the screen and input helper is not registered: reinstall the service with --account user"; got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
	useResidentSeams(t, testPipeName())
	_, err := platformCaptureScreen(context.Background(), screenParams{Monitor: "primary", MaxWidth: 1920, Format: "jpeg", Quality: 80})
	var rpc *proto.RPCError
	if !errors.As(err, &rpc) || rpc.Code != proto.ErrCaptureHelperUnavailable {
		t.Fatalf("err = %v, want capture_helper_unavailable", err)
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
