//go:build windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

var testPipeCounter atomic.Int64

func testPipeName() string {
	return fmt.Sprintf(`\\.\pipe\command-relay-screen-test-%d-%d`, windows.GetCurrentProcessId(), testPipeCounter.Add(1))
}

func stubResult() proto.ScreenCaptureResult {
	return proto.ScreenCaptureResult{
		Format: "jpeg", MimeType: "image/jpeg", Desktop: proto.ScreenDesktopDefault,
		Monitor: proto.ScreenMonitor{Primary: true, Width: 10, Height: 10}, Width: 10, Height: 10, Bytes: 4,
		Data: []byte{0xff, 0xd8, 0xff, 0xd9},
	}
}

// pipeAllAccess is what the system stores for the GENERIC_ALL the pipe DACL
// asks for: the generic right is mapped to the pipe's specific rights.
const pipeAllAccess = 0x1f01ff

// startTestServer serves a fresh pipe. The pipe exists when it returns, so a
// client can connect at once.
func startTestServer(t *testing.T, capture func(screenParams) (proto.ScreenCaptureResult, error)) string {
	t.Helper()
	name := testPipeName()
	ctx, cancel := context.WithCancel(context.Background())
	pipe, err := createScreenPipeWithRetry(ctx, name, time.Second)
	if err != nil || pipe == 0 {
		cancel()
		t.Fatalf("create the test pipe: handle %v, error %v", pipe, err)
	}
	done := make(chan error, 1)
	go func() { done <- serveScreenPipe(ctx, pipe, capture) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serveScreenResident returned %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("serveScreenResident did not stop after its context was cancelled")
		}
	})
	return name
}

func roundTrip(t *testing.T, name string, request []byte) screenHelperEnvelope {
	t.Helper()
	pipe, err := openScreenPipe(name, 5*time.Second)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	defer windows.CloseHandle(pipe)
	if err := writeAll(pipe, request, 5*time.Second); err != nil {
		t.Fatalf("write the request: %v", err)
	}
	out, err := readScreenResponse(pipe, 10*time.Second)
	if err != nil {
		t.Fatalf("read the response: %v", err)
	}
	var env screenHelperEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("response %q is not an envelope: %v", out, err)
	}
	return env
}

func TestResidentServesResultAndTypedErrors(t *testing.T) {
	var got atomic.Value
	name := startTestServer(t, func(p screenParams) (proto.ScreenCaptureResult, error) {
		got.Store(p)
		switch p.Monitor {
		case "2":
			return proto.ScreenCaptureResult{}, errSecureDesktopActive
		case "3":
			return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrScreenshotTooLarge, Message: "too big"}
		}
		return stubResult(), nil
	})

	env := roundTrip(t, name, encodeScreenRequest(screenParams{Monitor: "1", MaxWidth: 800, Format: "png"}))
	if env.Error != nil || env.Result == nil {
		t.Fatalf("envelope = %+v, want a result", env)
	}
	if want := (screenParams{Monitor: "1", MaxWidth: 800, Format: "png"}); got.Load() != want {
		t.Errorf("capture got %+v, want %+v", got.Load(), want)
	}
	if env.Result.Desktop != proto.ScreenDesktopDefault || string(env.Result.Data) != string(stubResult().Data) {
		t.Errorf("result = %+v", env.Result)
	}

	secure := roundTrip(t, name, encodeScreenRequest(screenParams{Monitor: "2", MaxWidth: 800, Format: "png"}))
	if secure.Result != nil || secure.Error == nil || secure.Error.Kind != screenKindSecureDesktopActive {
		t.Errorf("secure desktop envelope = %+v, want kind %s", secure, screenKindSecureDesktopActive)
	}
	large := roundTrip(t, name, encodeScreenRequest(screenParams{Monitor: "3", MaxWidth: 800, Format: "png"}))
	if large.Error == nil || large.Error.Kind != screenKindTooLarge || large.Error.Message != "too big" {
		t.Errorf("too large envelope = %+v", large)
	}
}

func TestResidentRejectsInvalidRequestsWithoutCapturing(t *testing.T) {
	var calls atomic.Int32
	name := startTestServer(t, func(screenParams) (proto.ScreenCaptureResult, error) {
		calls.Add(1)
		return stubResult(), nil
	})
	cases := []struct{ name, request, message string }{
		{"bad monitor", `{"monitor":"x"}` + "\n", `monitor must be "primary" or a non-negative index, got "x"`},
		{"oversize", `{"monitor":"` + strings.Repeat("1", 4000) + `"}` + "\n", "screen request is 1025 bytes, above the 1024 byte limit"},
	}
	for _, c := range cases {
		env := roundTrip(t, name, []byte(c.request))
		if env.Result != nil || env.Error == nil || env.Error.Kind != screenKindInvalidRequest || env.Error.Message != c.message {
			t.Errorf("%s: envelope = %+v, want invalid_request %q", c.name, env, c.message)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("capture ran %d times for invalid requests", n)
	}
}

func TestResidentServesConsecutiveClients(t *testing.T) {
	name := startTestServer(t, func(screenParams) (proto.ScreenCaptureResult, error) { return stubResult(), nil })
	for i := 0; i < 3; i++ {
		if env := roundTrip(t, name, encodeScreenRequest(screenParams{Monitor: "primary", MaxWidth: 800, Format: "png"})); env.Result == nil {
			t.Fatalf("client %d: envelope = %+v, want a result", i, env)
		}
	}
}

func TestRunScreenCaptureBoundsASlowCaptureAndRefusesAnotherUntilItEnds(t *testing.T) {
	release := make(chan struct{})
	var released bool
	releaseOnce := func() {
		if !released {
			released = true
			close(release)
		}
		for captureInFlight.Load() {
			time.Sleep(time.Millisecond)
		}
	}
	defer releaseOnce()

	_, err := runScreenCapture(func(screenParams) (proto.ScreenCaptureResult, error) {
		<-release
		return stubResult(), nil
	}, screenParams{}, 20*time.Millisecond)
	var rpc *proto.RPCError
	if !errors.As(err, &rpc) || rpc.Code != proto.ErrCaptureFailed || rpc.Message != "the capture did not finish within 20ms" {
		t.Fatalf("error = %v, want capture_failed after 20ms", err)
	}

	called := false
	_, err = runScreenCapture(func(screenParams) (proto.ScreenCaptureResult, error) {
		called = true
		return stubResult(), nil
	}, screenParams{}, time.Second)
	if !errors.As(err, &rpc) || rpc.Code != proto.ErrCaptureFailed || rpc.Message != "the previous capture is still running" || called {
		t.Fatalf("second capture: error = %v, called = %v, want a refusal while the first still runs", err, called)
	}

	releaseOnce()
	if _, err := runScreenCapture(func(screenParams) (proto.ScreenCaptureResult, error) { return stubResult(), nil }, screenParams{}, time.Second); err != nil {
		t.Fatalf("capture after the hung one ended: %v", err)
	}
}

func TestIoWithTimeoutDoesNotRunFnWithoutBudget(t *testing.T) {
	called := false
	timedOut, err := ioWithTimeout(0, 0, func() error {
		called = true
		return nil
	})
	if !timedOut || err != nil || called {
		t.Fatalf("timedOut = %v, err = %v, called = %v, want a timeout without running fn", timedOut, err, called)
	}
}

// A cancel only reaches an I/O call that is already pending, so one that fires
// between two calls of fn must still abort the next call.
func TestIoWithTimeoutCancelsACallThatStartsAfterTheDeadline(t *testing.T) {
	name := testPipeName()
	server, err := createScreenPipe(name)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(server)
	connected := make(chan struct{})
	go func() {
		windows.ConnectNamedPipe(server, nil)
		close(connected)
	}()
	client, err := openScreenPipe(name, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(client)
	<-connected

	started := time.Now()
	timedOut, err := ioWithTimeout(client, 50*time.Millisecond, func() error {
		time.Sleep(150 * time.Millisecond)
		var n uint32
		return windows.ReadFile(client, make([]byte, 8), &n, nil)
	})
	if !timedOut || err == nil {
		t.Fatalf("timedOut = %v, err = %v, want the read to be cancelled", timedOut, err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Errorf("the read ran for %s past a 50ms budget", took)
	}

	var n uint32
	if err := windows.WriteFile(server, []byte("x"), &n, nil); err != nil {
		t.Fatal(err)
	}
	var read uint32
	timedOut, err = ioWithTimeout(client, 2*time.Second, func() error {
		return windows.ReadFile(client, make([]byte, 8), &read, nil)
	})
	if timedOut || err != nil || read != 1 {
		t.Fatalf("next read: timedOut = %v, err = %v, read = %d, want a clean 1-byte read (no stale cancel)", timedOut, err, read)
	}
}

func TestResidentDropsAClientThatDripsTheRequestAndServesTheNext(t *testing.T) {
	name := testPipeName()
	pipe, err := createScreenPipe(name)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() {
		defer windows.CloseHandle(pipe)
		windows.ConnectNamedPipe(pipe, nil)
		_, err := readScreenRequestLine(pipe, 300*time.Millisecond)
		served <- err
	}()

	client, err := openScreenPipe(name, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(client)
	started := time.Now()
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(80 * time.Millisecond):
				var n uint32
				if windows.WriteFile(client, []byte(" "), &n, nil) != nil {
					return
				}
			}
		}
	}()
	defer close(stop)

	select {
	case err := <-served:
		if err == nil || err.Error() != "no complete request within 300ms" {
			t.Fatalf("read error = %v, want the total budget to run out", err)
		}
		if took := time.Since(started); took > 2*time.Second {
			t.Errorf("the dripping client held the pipe for %s", took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a client sending one byte at a time held the pipe past the read budget")
	}
}

func TestScreenPipeIsRestrictedToTheUserAndSystem(t *testing.T) {
	name := testPipeName()
	pipe, err := createScreenPipe(name)
	if err != nil {
		t.Fatalf("createScreenPipe: %v", err)
	}
	defer windows.CloseHandle(pipe)

	sd, err := windows.GetSecurityInfo(pipe, windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetSecurityInfo: %v", err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatalf("Control: %v", err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Errorf("the pipe DACL inherits entries (control %#x)", control)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("DACL: %v (%v)", dacl, err)
	}
	user, err := ownUserSID()
	if err != nil {
		t.Fatal(err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	if got := dacl.AceCount; got != 2 {
		t.Fatalf("the pipe DACL has %d entries, want 2", got)
	}
	var sids []string
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatalf("GetAce %d: %v", i, err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Mask != pipeAllAccess {
			t.Errorf("entry %d = type %d mask %#x, want an allow entry with %#x", i, ace.Header.AceType, ace.Mask, pipeAllAccess)
		}
		sids = append(sids, (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String())
	}
	if want := []string{user.String(), system.String()}; sids[0] != want[0] || sids[1] != want[1] {
		t.Errorf("the pipe DACL grants %v, want %v", sids, want)
	}
}

func TestSecondHelperOnTheSameNameGivesUpAfterTheRetryBudget(t *testing.T) {
	name := testPipeName()
	first, err := createScreenPipe(name)
	if err != nil {
		t.Fatalf("createScreenPipe: %v", err)
	}
	defer windows.CloseHandle(first)

	started := time.Now()
	err = serveScreenResident(context.Background(), name, 700*time.Millisecond, func(screenParams) (proto.ScreenCaptureResult, error) {
		return stubResult(), nil
	})
	if !errors.Is(err, errResidentAlreadyRunning) {
		t.Fatalf("error = %v, want errResidentAlreadyRunning", err)
	}
	if took := time.Since(started); took < residentRetryInterval {
		t.Errorf("gave up after %s, want at least one retry interval (%s)", took, residentRetryInterval)
	}
}

func TestSecondHelperTakesOverWhenTheFirstReleasesTheName(t *testing.T) {
	name := testPipeName()
	first, err := createScreenPipe(name)
	if err != nil {
		t.Fatalf("createScreenPipe: %v", err)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		windows.CloseHandle(first)
	}()

	ctx, cancel := context.WithCancel(context.Background())
	second, err := createScreenPipeWithRetry(ctx, name, 5*time.Second)
	if err != nil || second == 0 {
		t.Fatalf("the second helper did not get the pipe once the first released it: handle %v, error %v", second, err)
	}
	done := make(chan error, 1)
	go func() {
		done <- serveScreenPipe(ctx, second, func(screenParams) (proto.ScreenCaptureResult, error) { return stubResult(), nil })
	}()
	if env := roundTrip(t, name, encodeScreenRequest(screenParams{Monitor: "primary", MaxWidth: 800, Format: "png"})); env.Result == nil {
		t.Fatalf("envelope = %+v, want a result from the second helper", env)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("serveScreenResident returned %v", err)
	}
}
