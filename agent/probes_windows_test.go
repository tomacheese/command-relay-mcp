//go:build windows

package agent

import (
	"context"
	"errors"
	"testing"

	"command-relay-mcp/internal/proto"
)

func stubProbeSeams(t *testing.T, console uint32, user string, remote bool, helper func(uint32) (bool, error)) {
	t.Helper()
	oldID, oldUser, oldRemote, oldHelper, oldElevated := consoleSessionID, consoleSessionUser, remoteSessionActive, residentHelperCheck, elevatedServiceInfo
	t.Cleanup(func() {
		consoleSessionID, consoleSessionUser, remoteSessionActive, residentHelperCheck, elevatedServiceInfo = oldID, oldUser, oldRemote, oldHelper, oldElevated
	})
	elevatedServiceInfo = func() (elevatedServiceStatus, error) {
		return elevatedServiceStatus{State: elevatedServiceNotInstalled}, nil
	}
	consoleSessionID = func() uint32 { return console }
	consoleSessionUser = func(uint32) (string, error) { return user, nil }
	remoteSessionActive = func(uint32) (bool, error) { return remote, nil }
	residentHelperCheck = helper
}

func TestCollectProbesReportsSessionAndNeverSudo(t *testing.T) {
	stubProbeSeams(t, 1, "alice", false, func(uint32) (bool, error) { return true, nil })
	got := CollectProbes(context.Background())
	if got.Sudo != nil {
		t.Fatalf("sudo = %+v, want nil on Windows", got.Sudo)
	}
	if got.InteractiveSession == nil || got.InteractiveSession.Value != proto.SessionConsole {
		t.Fatalf("interactive_session = %+v, want console", got.InteractiveSession)
	}
	if got.ScreenCaptureScope == nil {
		t.Fatal("screen_capture_scope is nil")
	}
	if got.ElevatedInput == nil || got.ElevatedInput.Value != proto.ElevatedInputUnavailable {
		t.Fatalf("elevated_input = %+v, want unavailable while the component is not installed", got.ElevatedInput)
	}
}

func TestCollectProbesNoConsoleSession(t *testing.T) {
	stubProbeSeams(t, noConsoleSession, "", false, func(uint32) (bool, error) {
		t.Fatal("the helper must not be checked without a console user")
		return false, nil
	})
	got := CollectProbes(context.Background())
	if got.InteractiveSession.Value != proto.SessionNone || got.ScreenCaptureScope.Value != proto.ScopeNone {
		t.Fatalf("probes = %+v / %+v, want none / none", got.InteractiveSession, got.ScreenCaptureScope)
	}
}

func TestCollectProbesRemoteQueryFailureIsUnknown(t *testing.T) {
	stubProbeSeams(t, 1, "", false, nil)
	remoteSessionActive = func(uint32) (bool, error) { return false, errors.New("WTSEnumerateSessions: access denied") }
	got := CollectProbes(context.Background())
	if got.InteractiveSession.Value != proto.ProbeUnknown || got.ScreenCaptureScope.Value != proto.ProbeUnknown {
		t.Fatalf("probes = %+v / %+v, want unknown / unknown", got.InteractiveSession, got.ScreenCaptureScope)
	}
}
