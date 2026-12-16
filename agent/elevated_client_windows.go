//go:build windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"

	"command-relay-mcp/internal/proto"
	"command-relay-mcp/internal/winsvc"
)

// Seams so tests can point the client at an in-process service.
var (
	elevatedPipe        = elevatedPipeName
	elevatedServiceInfo = queryElevatedService
	consoleOwnerSIDOf   = consoleOwnerSID
)

type elevatedServiceStatus struct {
	// State is one of the elevatedService* values; StateName words the SCM
	// state when State is elevatedServiceOther.
	State     string
	StateName string
	// PID is the service process while it runs.
	PID uint32
}

// queryElevatedService asks the SCM about the component with the least rights
// that work for an unprivileged account: connect to the SCM and read one
// service's status.
func queryElevatedService() (elevatedServiceStatus, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return elevatedServiceStatus{}, fmt.Errorf("OpenSCManager: %w", err)
	}
	defer windows.CloseServiceHandle(scm)
	name, err := windows.UTF16PtrFromString(winsvc.ElevatedInputName)
	if err != nil {
		return elevatedServiceStatus{}, err
	}
	service, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return elevatedServiceStatus{State: elevatedServiceNotInstalled}, nil
		}
		return elevatedServiceStatus{}, fmt.Errorf("OpenService %s: %w", winsvc.ElevatedInputName, err)
	}
	defer windows.CloseServiceHandle(service)
	var status windows.SERVICE_STATUS_PROCESS
	var needed uint32
	if err := windows.QueryServiceStatusEx(service, windows.SC_STATUS_PROCESS_INFO, (*byte)(unsafe.Pointer(&status)), uint32(unsafe.Sizeof(status)), &needed); err != nil {
		return elevatedServiceStatus{}, fmt.Errorf("QueryServiceStatusEx %s: %w", winsvc.ElevatedInputName, err)
	}
	if status.CurrentState == windows.SERVICE_RUNNING {
		return elevatedServiceStatus{State: elevatedServiceRunning, PID: status.ProcessId}, nil
	}
	return elevatedServiceStatus{State: elevatedServiceOther, StateName: winsvc.StateName(svc.State(status.CurrentState))}, nil
}

// openElevatedPipe connects to the elevated pipe and proves that the service
// the SCM reports serves it, so typed text is never sent to a process that
// created the pipe name first. The handle is returned only for elevatedPipeOK.
func openElevatedPipe(st elevatedServiceStatus) (windows.Handle, string, error) {
	pipe, err := openScreenPipe(elevatedPipe, residentConnectTimeout)
	switch {
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return 0, elevatedPipeAccessDenied, nil
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND):
		return 0, elevatedPipeNotFound, nil
	case err != nil:
		return 0, elevatedPipeError, err
	}
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(pipe, &pid); err != nil {
		windows.CloseHandle(pipe)
		return 0, elevatedPipeError, fmt.Errorf("GetNamedPipeServerProcessId: %w", err)
	}
	if st.PID == 0 || pid != st.PID {
		windows.CloseHandle(pipe)
		return 0, elevatedPipeNotService, nil
	}
	return pipe, elevatedPipeOK, nil
}

// inputViaElevated runs one window or input operation through the elevated
// service. Nothing is written to the pipe before the server is verified.
func inputViaElevated(ctx context.Context, request []byte) (json.RawMessage, error) {
	if isLocalSystem() {
		return nil, elevatedUnavailable("the Agent runs as LocalSystem: the elevated input component is for user-account Agents")
	}
	session := consoleSessionID()
	if session == noConsoleSession {
		return nil, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "the machine has no console session"}
	}
	if name, err := consoleSessionUser(session); err == nil && name == "" {
		return nil, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "nobody is logged on to the console session"}
	}
	st, err := elevatedServiceInfo()
	switch {
	case err != nil:
		return nil, elevatedUnavailable("query the elevated input service: %v", err)
	case st.State == elevatedServiceNotInstalled:
		return nil, elevatedUnavailable("the elevated input component is not installed: %s", elevatedInstallHint)
	case st.State != elevatedServiceRunning:
		return nil, elevatedUnavailable("the elevated input service is %s, not running", st.StateName)
	}
	pipe, outcome, err := openElevatedPipe(st)
	switch outcome {
	case elevatedPipeOK:
	case elevatedPipeError:
		if errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "the elevated input service is busy; nothing was sent"}
		}
		return nil, elevatedUnavailable("connect to the elevated input pipe: %v", err)
	default:
		return nil, elevatedUnavailable("%s", elevatedPipeReason(outcome))
	}
	defer windows.CloseHandle(pipe)

	if err := writeAll(pipe, request, time.Until(deadlineOf(ctx))); err != nil {
		return nil, inputFailed("send the request to the elevated input service: %v", err)
	}
	out, err := readScreenResponse(pipe, time.Until(deadlineOf(ctx)))
	if err != nil {
		return nil, asInputError(err)
	}
	return decodeInputHelperOutput(out)
}

// collectElevatedInput measures the elevated_input probe. It connects to the
// pipe and closes it without sending a request.
func collectElevatedInput(session proto.Probe, console uint32, now time.Time) proto.Probe {
	in := elevatedInputInput{LocalSystem: isLocalSystem(), Session: session.Value, SessionReason: session.Reason}
	if in.LocalSystem || session.Value == proto.ProbeUnknown {
		return elevatedInputProbe(in, now)
	}
	st, err := elevatedServiceInfo()
	if err != nil {
		in.ServiceErr = err
		return elevatedInputProbe(in, now)
	}
	in.Service, in.ServiceState = st.State, st.StateName
	if st.State != elevatedServiceRunning || session.Value != proto.SessionConsole {
		return elevatedInputProbe(in, now)
	}
	owner, err := consoleOwnerSIDOf(console)
	if err != nil {
		in.Pipe, in.PipeErr = elevatedPipeError, err
		return elevatedInputProbe(in, now)
	}
	self, err := residentSelfSID()
	if err != nil {
		in.Pipe, in.PipeErr = elevatedPipeError, err
		return elevatedInputProbe(in, now)
	}
	if in.ConsoleOwnerErr = consoleOwnerAllowed(owner, self.String()); in.ConsoleOwnerErr != nil {
		return elevatedInputProbe(in, now)
	}
	pipe, outcome, err := openElevatedPipe(st)
	in.Pipe, in.PipeErr = outcome, err
	if pipe != 0 {
		windows.CloseHandle(pipe)
	}
	return elevatedInputProbe(in, now)
}

// consoleOwnerSID resolves the account logged on to session from the names
// WTS reports, because an unprivileged Agent cannot open that user's token.
func consoleOwnerSID(session uint32) (string, error) {
	name, err := consoleSessionUser(session)
	if err != nil || name == "" {
		return "", err
	}
	domain, err := wtsSessionString(session, wtsDomainName)
	if err != nil {
		return "", err
	}
	account := name
	if domain != "" {
		account = domain + `\` + name
	}
	sid, _, _, err := windows.LookupSID("", account)
	if err != nil {
		return "", fmt.Errorf("look up the console user %s: %w", account, err)
	}
	return sid.String(), nil
}
