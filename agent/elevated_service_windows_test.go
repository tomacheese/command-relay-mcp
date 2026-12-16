//go:build windows

package agent

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

type elevatedTestEnv struct {
	mu       sync.Mutex
	launches [][]byte
	// clientSID, clientExe, consoleSID and launch are what the seams answer.
	clientSID, clientExe, consoleSID string
	launch                           func(request []byte) ([]byte, error)
}

func (e *elevatedTestEnv) launched() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.launches)
}

// startElevatedTestService serves the elevated pipe in this process and points
// the client seams at it. The service runs as the test's own account, which the
// pipe ACL admits.
func startElevatedTestService(t *testing.T) *elevatedTestEnv {
	t.Helper()
	self, err := ownUserSID()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := &elevatedTestEnv{clientSID: self.String(), clientExe: exe, consoleSID: self.String()}
	env.launch = func([]byte) ([]byte, error) {
		return []byte(`{"input":{"steps_sent":1,"units_sent":2}}` + "\n"), nil
	}
	cfg := elevatedConfig{AllowedSID: self.String(), AgentExe: exe}
	name := testPipeName()

	oldLaunch, oldOwner, oldDetails := launchElevatedHelper, elevatedConsoleOwner, elevatedClientDetails
	oldPipe, oldInfo, oldID, oldUser := elevatedPipe, elevatedServiceInfo, consoleSessionID, consoleSessionUser
	t.Cleanup(func() {
		launchElevatedHelper, elevatedConsoleOwner, elevatedClientDetails = oldLaunch, oldOwner, oldDetails
		elevatedPipe, elevatedServiceInfo, consoleSessionID, consoleSessionUser = oldPipe, oldInfo, oldID, oldUser
	})
	launchElevatedHelper = func(_ context.Context, _ uint32, request []byte) ([]byte, error) {
		env.mu.Lock()
		env.launches = append(env.launches, request)
		env.mu.Unlock()
		return env.launch(request)
	}
	elevatedConsoleOwner = func(uint32) (string, error) { return env.consoleSID, nil }
	elevatedClientDetails = func(windows.Handle) (uint32, string, string, error) {
		return uint32(os.Getpid()), env.clientSID, env.clientExe, nil
	}
	elevatedPipe = name
	elevatedServiceInfo = func() (elevatedServiceStatus, error) {
		return elevatedServiceStatus{State: elevatedServiceRunning, PID: uint32(os.Getpid())}, nil
	}
	consoleSessionID = func() uint32 { return 1 }
	consoleSessionUser = func(uint32) (string, error) { return "alice", nil }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveElevatedInput(ctx, name, cfg) }()
	waitForPipe(t, name)
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the elevated service did not stop after its context was cancelled")
		}
	})
	return env
}

// waitForPipe blocks until the service has created its pipe: a client that
// connects earlier finds no pipe at all.
func waitForPipe(t *testing.T, name string) {
	t.Helper()
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, _, _ := procWaitNamedPipeW.Call(uintptr(unsafe.Pointer(namePtr)), 50); r != 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the pipe %s was not created within 5s", name)
}

func elevatedFocusRequest() []byte {
	return encodeInputRequest(helperOpWindowFocus, proto.WindowFocusParams{Window: 7, Elevated: true})
}

func callElevatedTest(t *testing.T, request []byte) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := inputViaElevated(ctx, request)
	return string(raw), err
}

func wantRPCCode(t *testing.T, err error, code string) *proto.RPCError {
	t.Helper()
	var rpc *proto.RPCError
	if !errors.As(err, &rpc) || rpc.Code != code {
		t.Fatalf("error = %v, want code %q", err, code)
	}
	return rpc
}

func TestElevatedServiceRunsAnAllowedRequest(t *testing.T) {
	env := startElevatedTestService(t)
	request := elevatedFocusRequest()
	got, err := callElevatedTest(t, request)
	if err != nil || got != `{"steps_sent":1,"units_sent":2}` {
		t.Fatalf("result = %s, err = %v", got, err)
	}
	if env.launched() != 1 || string(env.launches[0]) != string(request) {
		t.Fatalf("launches = %q, want the request line once", env.launches)
	}
}

func TestElevatedServiceRefusesOperationsOutsideTheAllowlist(t *testing.T) {
	env := startElevatedTestService(t)
	_, err := callElevatedTest(t, encodeInputRequest(helperOpWindowList, proto.WindowListParams{Limit: 1}))
	rpc := wantRPCCode(t, err, proto.ErrInvalidRequest)
	if want := `operation "window_list" is not served on the elevated path: only window_focus, keyboard_send and mouse_click are`; rpc.Message != want {
		t.Errorf("message = %q, want %q", rpc.Message, want)
	}
	if env.launched() != 0 {
		t.Errorf("a helper was launched for a refused operation")
	}
}

func TestElevatedServiceRefusesAnUnexpectedClient(t *testing.T) {
	for name, tweak := range map[string]func(*elevatedTestEnv){
		"other account": func(e *elevatedTestEnv) { e.clientSID = "S-1-5-21-1-2-3-9999" },
		"other image":   func(e *elevatedTestEnv) { e.clientExe = `C:\Temp\other.exe` },
	} {
		env := startElevatedTestService(t)
		tweak(env)
		_, err := callElevatedTest(t, elevatedFocusRequest())
		wantRPCCode(t, err, proto.ErrElevatedInputUnavailable)
		if env.launched() != 0 {
			t.Errorf("%s: a helper was launched for a refused client", name)
		}
	}
}

func TestElevatedServiceRefusesAnotherAccountAtTheConsole(t *testing.T) {
	env := startElevatedTestService(t)
	env.consoleSID = "S-1-5-21-1-2-3-9999"
	_, err := callElevatedTest(t, elevatedFocusRequest())
	rpc := wantRPCCode(t, err, proto.ErrNoInteractiveSession)
	if want := "the console session belongs to another account than the Agent's: nothing was sent"; rpc.Message != want {
		t.Errorf("message = %q, want %q", rpc.Message, want)
	}
	if env.launched() != 0 {
		t.Errorf("a helper was launched while another account owns the console")
	}
}

func TestElevatedServiceReportsALaunchFailureAsInputFailed(t *testing.T) {
	env := startElevatedTestService(t)
	env.launch = func([]byte) ([]byte, error) {
		return nil, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "CreateProcessAsUser: boom"}
	}
	_, err := callElevatedTest(t, elevatedFocusRequest())
	rpc := wantRPCCode(t, err, proto.ErrInputFailed)
	if rpc.Message != "CreateProcessAsUser: boom" {
		t.Errorf("message = %q", rpc.Message)
	}
}

func TestElevatedClientSendsNothingToAServerThatIsNotTheService(t *testing.T) {
	env := startElevatedTestService(t)
	elevatedServiceInfo = func() (elevatedServiceStatus, error) {
		return elevatedServiceStatus{State: elevatedServiceRunning, PID: uint32(os.Getpid()) + 1}, nil
	}
	_, err := callElevatedTest(t, elevatedFocusRequest())
	rpc := wantRPCCode(t, err, proto.ErrElevatedInputUnavailable)
	if want := "the elevated input pipe is not served by the elevated input service"; rpc.Message != want {
		t.Errorf("message = %q, want %q", rpc.Message, want)
	}
	if env.launched() != 0 {
		t.Errorf("the server received a request from a client that rejected it")
	}
}

func TestElevatedClientReportsAMissingService(t *testing.T) {
	startElevatedTestService(t)
	elevatedServiceInfo = func() (elevatedServiceStatus, error) {
		return elevatedServiceStatus{State: elevatedServiceNotInstalled}, nil
	}
	_, err := callElevatedTest(t, elevatedFocusRequest())
	rpc := wantRPCCode(t, err, proto.ErrElevatedInputUnavailable)
	if want := "the elevated input component is not installed: run `command-relay-agent install-elevated-input` in an elevated prompt"; rpc.Message != want {
		t.Errorf("message = %q, want %q", rpc.Message, want)
	}
}

func TestCollectElevatedInputReportsAvailableWithoutSendingARequest(t *testing.T) {
	env := startElevatedTestService(t)
	oldOwner := consoleOwnerSIDOf
	t.Cleanup(func() { consoleOwnerSIDOf = oldOwner })
	consoleOwnerSIDOf = func(uint32) (string, error) { return env.consoleSID, nil }
	got := collectElevatedInput(proto.Probe{Value: proto.SessionConsole}, 1, time.Now())
	if got.Value != proto.ElevatedInputAvailable || got.Reason != "" {
		t.Fatalf("probe = %+v, want available", got)
	}
	if env.launched() != 0 {
		t.Errorf("the probe launched a helper")
	}
}
