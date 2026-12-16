//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

const (
	wtsClientProtocolType = 16 // WTS_INFO_CLASS WTSClientProtocolType
	wtsProtocolRDP        = 2
)

// Seams so tests can choose the machine state without a real console session.
var (
	remoteSessionActive = wtsRemoteSessionActive
	residentHelperCheck = checkResidentHelper
)

// CollectProbes measures what a Windows Agent reports: who owns the screen,
// what screen_capture can capture from here and whether elevated input can be
// delivered. All are read-only: the helper checks open a pipe and close it
// without sending a request.
func CollectProbes(ctx context.Context) proto.Probes {
	now := time.Now()
	console := consoleSessionID()
	consoleExists := console != noConsoleSession

	var user string
	var userErr error
	if consoleExists {
		user, userErr = consoleSessionUser(console)
	}
	remote, remoteErr := remoteSessionActive(console)
	if userErr == nil && user == "" && remoteErr != nil {
		userErr = remoteErr
	}
	session := sessionProbe(consoleExists, user, userErr, remote, now)

	in := screenScopeInput{
		LocalSystem: isLocalSystem(), Session: session.Value, SessionReason: session.Reason, ConsoleExists: consoleExists,
	}
	if !in.LocalSystem {
		in.RegistrationReason = ScreenCaptureUnavailableReason()
		if in.RegistrationReason == "" && session.Value == proto.SessionConsole {
			in.HelperReachable, in.HelperErr = residentHelperCheck(console)
		}
	}
	scope := screenScopeProbe(in, now)
	elevated := collectElevatedInput(session, console, now)
	return proto.Probes{InteractiveSession: &session, ScreenCaptureScope: &scope, ElevatedInput: &elevated}
}

// checkResidentHelper reports whether this account's helper serves the capture
// pipe of the console session. A missing pipe or a pipe this account may not
// open (the pipe's ACL admits only the helper's own account and SYSTEM) means
// no helper of ours; any other failure is returned as an error.
func checkResidentHelper(session uint32) (bool, error) {
	pipe, err := openScreenPipe(residentPipeName(session), residentConnectTimeout)
	switch {
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND), errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return false, nil
	case err != nil:
		return false, err
	}
	defer windows.CloseHandle(pipe)
	if err := verifyScreenPipeServer(pipe, session); err != nil {
		var rpcErr *proto.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == proto.ErrCaptureHelperUnavailable {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// wtsRemoteSessionActive reports whether a session other than the console is
// active over RDP.
func wtsRemoteSessionActive(console uint32) (bool, error) {
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count); err != nil {
		return false, fmt.Errorf("WTSEnumerateSessions: %w", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	for _, s := range unsafe.Slice(sessions, count) {
		if s.State != windows.WTSActive || s.SessionID == console {
			continue
		}
		var buf *uint16
		var size uint32
		r, _, callErr := procWTSQuerySessionInformationW.Call(0, uintptr(s.SessionID), wtsClientProtocolType, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)))
		if r == 0 {
			return false, fmt.Errorf("WTSQuerySessionInformation(protocol): %w", callErr)
		}
		protocol := *buf
		procWTSFreeMemory.Call(uintptr(unsafe.Pointer(buf)))
		if protocol == wtsProtocolRDP {
			return true, nil
		}
	}
	return false, nil
}
