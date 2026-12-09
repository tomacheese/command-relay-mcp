//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

const (
	screenCaptureTimeout = 20 * time.Second
	pipeDrainGrace       = 2 * time.Second
	// screenHelperMaxOutput bounds what the Agent reads from the helper: the
	// image is capped at proto.MaxScreenCaptureBytes before base64 and JSON.
	screenHelperMaxOutput = 16 << 20
	noConsoleSession      = 0xFFFFFFFF
	errNoUserToken        = windows.Errno(1008) // ERROR_NO_TOKEN: nobody is logged on
	extendedStartupInfo   = 0x00080000          // EXTENDED_STARTUPINFO_PRESENT
)

// screenSem allows one capture at a time so concurrent calls cannot pile up
// helpers.
var screenSem = make(chan struct{}, 1)

// isLocalSystem reports whether the Agent runs as LocalSystem, the only
// account that may launch a process into another session.
func isLocalSystem() bool {
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && user.User.Sid.Equals(system)
}

// ScreenCaptureIsLocalSystem reports whether the Agent runs as LocalSystem,
// which is the only account whose capture path also reaches the secure
// desktop.
func ScreenCaptureIsLocalSystem() bool { return isLocalSystem() }

// ScreenCaptureUnavailableReason says why screen.capture has no capture path
// in this process, or returns "" when it has one. A user-account Agent has one
// when the resident helper is registered for logon; whether the helper runs
// right now is reported by the call itself.
func ScreenCaptureUnavailableReason() string {
	if isLocalSystem() {
		return ""
	}
	value, err := readScreenRunValue()
	exe, exeErr := os.Executable()
	if exeErr != nil {
		return "locate the Agent executable: " + exeErr.Error()
	}
	return screenCaptureReason(false, value, err, exe)
}

func platformCaptureScreen(ctx context.Context, p screenParams) (proto.ScreenCaptureResult, error) {
	select {
	case screenSem <- struct{}{}:
		defer func() { <-screenSem }()
	case <-ctx.Done():
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrTimeout, Message: "another screen capture is still running"}
	}
	ctx, cancel := context.WithTimeout(ctx, screenCaptureTimeout)
	defer cancel()

	started := time.Now()
	if !isLocalSystem() {
		res, err := captureViaResident(ctx, p)
		logScreenCapture(screenStageResident, res, err, time.Since(started))
		return res, err
	}
	session := windows.WTSGetActiveConsoleSessionId()
	if session == noConsoleSession {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "the machine has no console session to capture"}
	}

	stage := screenStageUser
	var userToken windows.Token
	if err := windows.WTSQueryUserToken(session, &userToken); err != nil {
		if !errors.Is(err, errNoUserToken) {
			return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "WTSQueryUserToken: " + err.Error()}
		}
		stage = screenStageSystem
	}

	var res proto.ScreenCaptureResult
	var err error
	if stage == screenStageUser {
		res, err = runScreenHelper(ctx, userToken, p, stage)
		userToken.Close()
		if errors.Is(err, errSecureDesktopActive) {
			stage = screenStageSystem
		}
	}
	if stage == screenStageSystem {
		res, err = runSystemStage(ctx, session, p)
	}
	logScreenCapture(stage, res, err, time.Since(started))
	return res, err
}

func runSystemStage(ctx context.Context, session uint32, p screenParams) (proto.ScreenCaptureResult, error) {
	token, err := systemTokenForSession(session)
	if err != nil {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "prepare the SYSTEM token: " + err.Error()}
	}
	defer token.Close()
	return runScreenHelper(ctx, token, p, screenStageSystem)
}

// systemTokenForSession duplicates the Agent's own token as a primary token
// retargeted to session. SetTokenInformation(TokenSessionId) needs
// SeTcbPrivilege, which LocalSystem holds.
func systemTokenForSession(session uint32) (windows.Token, error) {
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE, &self); err != nil {
		return 0, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer self.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(self, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		return 0, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	if err := windows.SetTokenInformation(dup, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), uint32(unsafe.Sizeof(session))); err != nil {
		dup.Close()
		return 0, fmt.Errorf("SetTokenInformation(TokenSessionId): %w", err)
	}
	return dup, nil
}

// runScreenHelper starts this executable with token in the token's session,
// reads the result from its stdout pipe and always waits for the process.
// Launching must happen in the Agent process itself: a child of the process
// backend sits in a Job Object, where CreateProcessAsUser is denied.
func runScreenHelper(ctx context.Context, token windows.Token, p screenParams, stage string) (proto.ScreenCaptureResult, error) {
	exe, err := os.Executable()
	if err != nil {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "locate the Agent executable: " + err.Error()}
	}

	inherit := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	var readEnd, writeEnd windows.Handle
	if err := windows.CreatePipe(&readEnd, &writeEnd, inherit, 0); err != nil {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "CreatePipe: " + err.Error()}
	}
	if err := windows.SetHandleInformation(readEnd, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		windows.CloseHandle(readEnd)
		windows.CloseHandle(writeEnd)
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "SetHandleInformation: " + err.Error()}
	}
	reader := os.NewFile(uintptr(readEnd), "screen-helper-stdout")
	defer reader.Close()

	proc, err := startScreenHelper(token, exe, screenHelperArgs(p, stage), writeEnd)
	windows.CloseHandle(writeEnd)
	if err != nil {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: err.Error()}
	}
	defer windows.CloseHandle(proc)

	type readResult struct {
		out []byte
		err error
	}
	done := make(chan readResult, 1)
	go func() {
		out, err := io.ReadAll(io.LimitReader(reader, screenHelperMaxOutput+1))
		done <- readResult{out, err}
	}()

	remaining := time.Until(deadlineOf(ctx))
	event, waitErr := windows.WaitForSingleObject(proc, uint32(max(remaining.Milliseconds(), 0)))
	if waitErr != nil || event != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(proc, 1)
		windows.WaitForSingleObject(proc, 5000)
		reader.Close()
		<-done
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrTimeout, Message: fmt.Sprintf("the capture helper did not finish within %s", screenCaptureTimeout)}
	}
	var r readResult
	select {
	case r = <-done:
	case <-time.After(pipeDrainGrace):
		// A child started elsewhere in the Agent can inherit the write end
		// and keep it open after the helper exited; everything the helper
		// wrote is already buffered, so stop waiting for EOF.
		reader.Close()
		r = <-done
		if len(r.out) > 0 {
			r.err = nil
		}
	}
	if r.err != nil {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "read the capture helper output: " + r.err.Error()}
	}
	if len(r.out) > screenHelperMaxOutput {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: fmt.Sprintf("the capture helper wrote more than %d bytes", screenHelperMaxOutput)}
	}
	var exitCode uint32
	windows.GetExitCodeProcess(proc, &exitCode)
	if len(r.out) == 0 {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: fmt.Sprintf("the capture helper exited with code %d and wrote no output", exitCode)}
	}
	return decodeScreenHelperOutput(r.out)
}

func deadlineOf(ctx context.Context) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return time.Now().Add(screenCaptureTimeout)
}

// startScreenHelper runs exe with args as token on winsta0\default. The helper
// inherits only stdout.
func startScreenHelper(token windows.Token, exe string, args []string, stdout windows.Handle) (windows.Handle, error) {
	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exe}, args...)))
	if err != nil {
		return 0, fmt.Errorf("build the helper command line: %w", err)
	}
	exePtr, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return 0, fmt.Errorf("build the helper path: %w", err)
	}
	desktop, _ := windows.UTF16PtrFromString(`winsta0\default`)

	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, token, false); err != nil {
		return 0, fmt.Errorf("CreateEnvironmentBlock: %w", err)
	}
	defer windows.DestroyEnvironmentBlock(env)

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return 0, fmt.Errorf("NewProcThreadAttributeList: %w", err)
	}
	defer attrs.Delete()
	handles := []windows.Handle{stdout}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles[0])); err != nil {
		return 0, fmt.Errorf("restrict inherited handles: %w", err)
	}

	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdOutput = stdout
	si.Desktop = desktop
	si.ProcThreadAttributeList = attrs.List()

	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT | extendedStartupInfo)
	if err := windows.CreateProcessAsUser(token, exePtr, cmdline, nil, nil, true, flags, env, nil, &si.StartupInfo, &pi); err != nil {
		return 0, fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	windows.CloseHandle(pi.Thread)
	return pi.Process, nil
}

func logScreenCapture(stage string, res proto.ScreenCaptureResult, err error, took time.Duration) {
	outcome := "ok desktop=" + res.Desktop
	if err != nil {
		outcome = "error: " + err.Error()
	}
	log.Printf("agent: screen capture stage=%s took=%s %s", stage, took.Round(time.Millisecond), outcome)
}
