//go:build windows

package agent

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

// useResidentSeams points the client at pipe in the test process's own
// session and account, and restores the real functions afterwards.
func useResidentSeams(t *testing.T, pipe string) {
	t.Helper()
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		t.Fatal(err)
	}
	oldSession, oldUser, oldName, oldSID := consoleSessionID, consoleSessionUser, residentPipeName, residentSelfSID
	t.Cleanup(func() {
		consoleSessionID, consoleSessionUser, residentPipeName, residentSelfSID = oldSession, oldUser, oldName, oldSID
	})
	consoleSessionID = func() uint32 { return session }
	consoleSessionUser = func(uint32) (string, error) { return "tester", nil }
	residentPipeName = func(uint32) string { return pipe }
}

func capture(t *testing.T) (proto.ScreenCaptureResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return captureViaResident(ctx, screenParams{Monitor: "primary", MaxWidth: 800, Format: "png"})
}

func wantScreenError(t *testing.T, err error, code, message string) {
	t.Helper()
	var rpc *proto.RPCError
	if !errors.As(err, &rpc) {
		t.Fatalf("error = %v, want an RPC error %s", err, code)
	}
	if rpc.Code != code || (message != "" && rpc.Message != message) {
		t.Fatalf("error = %s: %q, want %s: %q", rpc.Code, rpc.Message, code, message)
	}
}

func TestCaptureViaResidentReturnsTheHelperResult(t *testing.T) {
	name := startTestServer(t, func(screenParams) (proto.ScreenCaptureResult, error) { return stubResult(), nil })
	useResidentSeams(t, name)
	res, err := capture(t)
	if err != nil {
		t.Fatalf("captureViaResident: %v", err)
	}
	if res.Desktop != proto.ScreenDesktopDefault || string(res.Data) != string(stubResult().Data) {
		t.Errorf("result = %+v", res)
	}
}

func TestCaptureViaResidentMapsTheSecureDesktop(t *testing.T) {
	name := startTestServer(t, func(screenParams) (proto.ScreenCaptureResult, error) {
		return proto.ScreenCaptureResult{}, errSecureDesktopActive
	})
	useResidentSeams(t, name)
	res, err := capture(t)
	wantScreenError(t, err, proto.ErrSecureDesktopActive, "the secure desktop (lock screen, UAC prompt) is active and cannot be captured when the Agent runs as a user account")
	if len(res.Data) != 0 {
		t.Errorf("an image came back with the secure desktop error: %+v", res)
	}
}

func TestCaptureViaResidentWithoutAHelperIsUnavailable(t *testing.T) {
	useResidentSeams(t, testPipeName())
	_, err := capture(t)
	wantScreenError(t, err, proto.ErrCaptureHelperUnavailable, "")
	if !strings.HasPrefix(err.Error(), "capture_helper_unavailable: the screen capture helper is not running in the console session") {
		t.Errorf("message = %q", err.Error())
	}
}

func TestCaptureViaResidentReportsNoLogonAndNoConsole(t *testing.T) {
	useResidentSeams(t, testPipeName())
	consoleSessionUser = func(uint32) (string, error) { return "", nil }
	_, err := capture(t)
	wantScreenError(t, err, proto.ErrNoInteractiveSession, "nobody is logged on to the console session")

	consoleSessionID = func() uint32 { return noConsoleSession }
	_, err = capture(t)
	wantScreenError(t, err, proto.ErrNoInteractiveSession, "the machine has no console session to capture")
}

func TestCaptureViaResidentIgnoresASessionUserLookupFailure(t *testing.T) {
	name := startTestServer(t, func(screenParams) (proto.ScreenCaptureResult, error) { return stubResult(), nil })
	useResidentSeams(t, name)
	consoleSessionUser = func(uint32) (string, error) { return "", errors.New("access denied") }
	if _, err := capture(t); err != nil {
		t.Fatalf("captureViaResident: %v", err)
	}
}

func TestCaptureViaResidentSendsNothingToAServerOfAnotherAccount(t *testing.T) {
	var calls atomic.Int32
	name := startTestServer(t, func(screenParams) (proto.ScreenCaptureResult, error) {
		calls.Add(1)
		return stubResult(), nil
	})
	useResidentSeams(t, name)
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	residentSelfSID = func() (*windows.SID, error) { return everyone, nil }

	_, err = capture(t)
	wantScreenError(t, err, proto.ErrCaptureHelperUnavailable, "the screen capture pipe is not served by this account's helper in the console session")
	if n := calls.Load(); n != 0 {
		t.Errorf("the server received %d requests from a client that rejected it", n)
	}
}

func TestCaptureViaResidentRejectsAnOversizedResponse(t *testing.T) {
	name := startTestServer(t, func(screenParams) (proto.ScreenCaptureResult, error) {
		res := stubResult()
		res.Data = make([]byte, 13<<20) // about 17.3 MiB once base64 encoded in JSON
		return res, nil
	})
	useResidentSeams(t, name)
	_, err := capture(t)
	wantScreenError(t, err, proto.ErrCaptureFailed, "the capture helper wrote more than 16777216 bytes")
}

func TestCaptureViaResidentReportsAHelperThatHangsUp(t *testing.T) {
	name := testPipeName()
	pipe, err := createScreenPipe(name)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer windows.CloseHandle(pipe)
		windows.ConnectNamedPipe(pipe, nil)
		if _, err := readScreenRequestLine(pipe, 5*time.Second); err != nil {
			return
		}
		windows.DisconnectNamedPipe(pipe)
	}()
	useResidentSeams(t, name)
	_, err = capture(t)
	wantScreenError(t, err, proto.ErrCaptureFailed, "the screen capture helper closed the connection without a response")
}
