//go:build windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

const (
	residentConnectTimeout = 3 * time.Second
	wtsUserName            = 5 // WTS_INFO_CLASS WTSUserName
	wtsDomainName          = 7 // WTS_INFO_CLASS WTSDomainName
)

// Seams so tests can point the client at an in-process server and a chosen
// console session and identity.
var (
	consoleSessionID   = windows.WTSGetActiveConsoleSessionId
	consoleSessionUser = wtsSessionUserName
	residentPipeName   = screenPipeName
	residentSelfSID    = ownUserSID
)

var (
	wtsapi32                        = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQuerySessionInformationW = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory               = wtsapi32.NewProc("WTSFreeMemory")
	procWaitNamedPipeW              = kernel32.NewProc("WaitNamedPipeW")
)

func wtsSessionUserName(session uint32) (string, error) {
	return wtsSessionString(session, wtsUserName)
}

func wtsSessionString(session uint32, infoClass uintptr) (string, error) {
	var buf *uint16
	var size uint32
	r, _, callErr := procWTSQuerySessionInformationW.Call(0, uintptr(session), infoClass, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return "", fmt.Errorf("WTSQuerySessionInformation: %w", callErr)
	}
	defer procWTSFreeMemory.Call(uintptr(unsafe.Pointer(buf)))
	return windows.UTF16PtrToString(buf), nil
}

func helperUnavailable(format string, args ...any) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrCaptureHelperUnavailable, Message: fmt.Sprintf(format, args...)}
}

func screenCaptureFailed(format string, args ...any) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrCaptureFailed, Message: fmt.Sprintf(format, args...)}
}

// callResident sends one request line to the helper that stays resident in
// the console session and returns its raw response. It is the only way for an
// Agent that does not run as LocalSystem to reach the interactive desktop.
func callResident(ctx context.Context, request []byte) ([]byte, error) {
	session := consoleSessionID()
	if session == noConsoleSession {
		return nil, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "the machine has no console session to capture"}
	}
	if name, err := consoleSessionUser(session); err == nil && name == "" {
		return nil, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "nobody is logged on to the console session"}
	}

	pipe, err := openScreenPipe(residentPipeName(session), residentConnectTimeout)
	if err != nil {
		return nil, helperUnavailable("the screen capture helper is not running in the console session: it starts at logon (install --account user registers it), and it only runs for the account the Agent service uses (%v)", err)
	}
	defer windows.CloseHandle(pipe)

	if err := verifyScreenPipeServer(pipe, session); err != nil {
		return nil, err
	}

	remaining := time.Until(deadlineOf(ctx))
	if err := writeAll(pipe, request, remaining); err != nil {
		return nil, screenCaptureFailed("send the request to the screen capture helper: %v", err)
	}
	return readScreenResponse(pipe, time.Until(deadlineOf(ctx)))
}

func captureViaResident(ctx context.Context, p screenParams) (proto.ScreenCaptureResult, error) {
	out, err := callResident(ctx, encodeScreenRequest(p))
	if err != nil {
		return proto.ScreenCaptureResult{}, err
	}
	res, err := decodeScreenHelperOutput(out)
	if errors.Is(err, errSecureDesktopActive) {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrSecureDesktopActive, Message: "the secure desktop (lock screen, UAC prompt) is active and cannot be captured when the Agent runs as a user account"}
	}
	return res, err
}

// inputViaResident runs one window or input operation in the resident helper.
func inputViaResident(ctx context.Context, request []byte) (json.RawMessage, error) {
	out, err := callResident(ctx, request)
	if err != nil {
		return nil, asInputError(err)
	}
	return decodeInputHelperOutput(out)
}

// asInputError words a transport failure shared with capture as an input
// failure; the other codes already fit.
func asInputError(err error) error {
	var rpc *proto.RPCError
	if errors.As(err, &rpc) && rpc.Code == proto.ErrCaptureFailed {
		return &proto.RPCError{Code: proto.ErrInputFailed, Message: rpc.Message}
	}
	return err
}

// openScreenPipe connects with anonymous impersonation so a server cannot act
// as this account.
func openScreenPipe(name string, wait time.Duration) (windows.Handle, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	deadline := time.Now().Add(wait)
	for {
		handle, err := windows.CreateFile(namePtr, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.SECURITY_SQOS_PRESENT, 0)
		if err == nil {
			return handle, nil
		}
		remaining := time.Until(deadline)
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) || remaining <= 0 {
			return 0, err
		}
		procWaitNamedPipeW.Call(uintptr(unsafe.Pointer(namePtr)), uintptr(remaining.Milliseconds()))
	}
}

// verifyScreenPipeServer rejects a pipe that another process created first:
// the helper must be this account's process in the console session.
func verifyScreenPipeServer(pipe windows.Handle, session uint32) error {
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(pipe, &pid); err != nil {
		return helperUnavailable("cannot tell which process serves the screen capture pipe: %v", err)
	}
	serverSession, serverSID, err := processSessionAndOwner(pid)
	if err != nil {
		return helperUnavailable("cannot inspect the process that serves the screen capture pipe: %v", err)
	}
	self, err := residentSelfSID()
	if err != nil {
		return screenCaptureFailed("%v", err)
	}
	if serverSession != session || !serverSID.Equals(self) {
		return helperUnavailable("the screen capture pipe is not served by this account's helper in the console session")
	}
	return nil
}

// readScreenResponse reads until the helper closes the pipe, bounded in size
// and time.
func readScreenResponse(pipe windows.Handle, timeout time.Duration) ([]byte, error) {
	var out []byte
	chunk := make([]byte, 64<<10)
	timedOut, err := ioWithTimeout(pipe, max(timeout, 0), func() error {
		for len(out) <= screenHelperMaxOutput {
			var n uint32
			err := windows.ReadFile(pipe, chunk, &n, nil)
			out = append(out, chunk[:n]...)
			if err != nil {
				if isPipeEnd(err) || errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
		}
		return nil
	})
	switch {
	case timedOut:
		return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: fmt.Sprintf("the screen capture helper did not answer within %s", screenCaptureTimeout)}
	case err != nil:
		return nil, screenCaptureFailed("read the screen capture helper response: %v", err)
	case len(out) > screenHelperMaxOutput:
		return nil, screenCaptureFailed("the capture helper wrote more than %d bytes", screenHelperMaxOutput)
	case len(out) == 0:
		return nil, screenCaptureFailed("the screen capture helper closed the connection without a response")
	}
	return out, nil
}
